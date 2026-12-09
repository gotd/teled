package db

import (
	"context"
	"strconv"

	"github.com/go-faster/errors"

	"github.com/gotd/teled"
)

// GetDialogs returns the caller's conversations in a folder (or, with
// AllFolders, in any), newest activity first.
func (db *DB) GetDialogs(ctx context.Context, self int64, folderID, limit int) ([]teled.Dialog, error) {
	q := `
SELECT g.peer, g.top, g.unread, g.read_inbox, g.read_outbox, COALESCE(f.folder_id, 0)
FROM (
    SELECT peer,
           MAX(message_id) AS top,
           COUNT(*) FILTER (WHERE unread AND NOT out) AS unread,
           COALESCE(MAX(message_id) FILTER (WHERE NOT out AND NOT unread), 0) AS read_inbox,
           COALESCE(MAX(message_id) FILTER (WHERE out AND peer_read), 0) AS read_outbox
    FROM (
        SELECT r.message_id, r.out, r.unread,
               CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END AS peer,
               -- Another holder read it: the peer, or a member of the group.
               EXISTS (SELECT 1 FROM message_refs pr
                       WHERE pr.global_id = r.global_id AND NOT pr.out AND NOT pr.unread) AS peer_read
        FROM message_refs r
        JOIN messages m ON m.global_id = r.global_id
        WHERE r.user_id = $1 AND NOT m.deleted
    ) s
    GROUP BY peer
) g
LEFT JOIN dialog_folders f ON f.user_id = $1 AND f.peer = g.peer
WHERE $2 < 0 OR COALESCE(f.folder_id, 0) = $2
ORDER BY g.top DESC
LIMIT ` + strconv.Itoa(limit)

	rows, err := db.pool.Query(ctx, q, self, folderID)
	if err != nil {
		return nil, errors.Wrap(err, "query")
	}
	defer rows.Close()

	var dialogs []teled.Dialog

	for rows.Next() {
		var d teled.Dialog
		if err := rows.Scan(
			&d.Peer, &d.TopMessageID, &d.UnreadCount, &d.ReadInboxMaxID, &d.ReadOutboxMaxID, &d.FolderID,
		); err != nil {
			return nil, errors.Wrap(err, "scan")
		}

		dialogs = append(dialogs, d)
	}

	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "rows")
	}

	return dialogs, nil
}

// EditPeerFolders moves the caller's dialogs between folders. The main list
// is the absence of a row.
func (db *DB) EditPeerFolders(ctx context.Context, self int64, peers []teled.FolderPeer) (int, error) {
	if len(peers) == 0 {
		st, err := db.GetState(ctx, self)
		return st.Pts, err
	}

	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return 0, errors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	for _, p := range peers {
		if p.FolderID == teled.FolderMain {
			_, err = tx.Exec(ctx, `DELETE FROM dialog_folders WHERE user_id = $1 AND peer = $2`, self, p.Peer)
		} else {
			_, err = tx.Exec(ctx, `
INSERT INTO dialog_folders (user_id, peer, folder_id) VALUES ($1, $2, $3)
ON CONFLICT (user_id, peer) DO UPDATE SET folder_id = excluded.folder_id`,
				self, p.Peer, p.FolderID)
		}

		if err != nil {
			return 0, errors.Wrap(err, "set folder")
		}
	}

	pts, err := allocatePts(ctx, tx, self, len(peers))
	if err != nil {
		return 0, errors.Wrap(err, "allocate")
	}

	if err := logUpdate(ctx, tx, self, pts, len(peers), updFolder, nil, teled.EncodeFolders(peers)); err != nil {
		return 0, errors.Wrap(err, "log folders")
	}

	if err := tx.Commit(ctx); err != nil {
		return 0, errors.Wrap(err, "commit")
	}

	return pts, nil
}

// DialogFolders returns the folder of each dialog not in the main list.
func (db *DB) DialogFolders(ctx context.Context, self int64) (map[int64]int, error) {
	rows, err := db.pool.Query(ctx, `SELECT peer, folder_id FROM dialog_folders WHERE user_id = $1`, self)
	if err != nil {
		return nil, errors.Wrap(err, "query")
	}
	defer rows.Close()

	out := map[int64]int{}

	for rows.Next() {
		var (
			peer   int64
			folder int
		)

		if err := rows.Scan(&peer, &folder); err != nil {
			return nil, errors.Wrap(err, "scan")
		}

		out[peer] = folder
	}

	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "rows")
	}

	return out, nil
}

// ReadHistory marks the caller's incoming messages from peer up to maxID as
// read, logging the caller's inbox-read event and, when any of the peer's
// messages were read, the peer's read-receipt.
func (db *DB) ReadHistory(ctx context.Context, self, peer, maxID int64) (teled.ReadResult, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	// Each sender's max outgoing local id among the messages being read, for
	// the read-receipts.
	var res teled.ReadResult

	rows, err := tx.Query(ctx, `
SELECT pr.user_id, MAX(pr.message_id)
FROM message_refs r
JOIN messages m ON m.global_id = r.global_id
JOIN message_refs pr ON pr.global_id = r.global_id AND pr.user_id = m.from_user_id AND pr.out
WHERE r.user_id = $1 AND NOT r.out AND r.message_id <= $2 AND m.from_user_id <> $1
  AND (CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END) = $3
GROUP BY pr.user_id
ORDER BY pr.user_id`,
		self, maxID, peer,
	)
	if err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "outbox max")
	}

	for rows.Next() {
		var rc teled.Receipt
		if err := rows.Scan(&rc.UserID, &rc.MaxID); err != nil {
			rows.Close()

			return teled.ReadResult{}, errors.Wrap(err, "scan outbox max")
		}

		res.Receipts = append(res.Receipts, rc)
	}

	rows.Close()

	if err := rows.Err(); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "outbox max rows")
	}

	if _, err := tx.Exec(ctx, `
UPDATE message_refs r SET unread = false
FROM messages m
WHERE r.global_id = m.global_id AND r.user_id = $1 AND NOT r.out AND r.message_id <= $2
  AND (CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END) = $3`,
		self, maxID, peer,
	); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "mark read")
	}

	if err := tx.QueryRow(ctx, `
SELECT count(*)
FROM message_refs r
JOIN messages m ON m.global_id = r.global_id
WHERE r.user_id = $1 AND NOT r.out AND r.unread
  AND (CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END) = $2`,
		self, peer,
	).Scan(&res.UnreadCount); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "remaining unread")
	}

	if res.InboxPts, err = allocatePts(ctx, tx, self, 1); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "allocate inbox")
	}

	if err := logUpdate(ctx, tx, self, res.InboxPts, 1, updReadInbox, nil, teled.EncodeRead(peer, maxID)); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "log read")
	}

	// A sender sees the private chat with the reader, or the group.
	key := self
	if peer < 0 {
		key = peer
	}

	for i := range res.Receipts {
		rc := &res.Receipts[i]
		if rc.Pts, err = allocatePts(ctx, tx, rc.UserID, 1); err != nil {
			return teled.ReadResult{}, errors.Wrap(err, "allocate outbox")
		}

		if err := logUpdate(ctx, tx, rc.UserID, rc.Pts, 1, updReadOutbox, nil, teled.EncodeRead(key, rc.MaxID)); err != nil {
			return teled.ReadResult{}, errors.Wrap(err, "log receipt")
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ReadResult{}, errors.Wrap(err, "commit")
	}

	return res, nil
}
