package db

import (
	"context"
	"errors"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// EditMessage applies edit to a message the caller sent, returning the data
// needed to emit edit updates to both participants.
func (db *DB) EditMessage(ctx context.Context, self, localID int64, edit teled.MessageEdit) (teled.EditResult, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.EditResult{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var globalID int64
	if err := tx.QueryRow(ctx,
		`SELECT global_id FROM message_refs WHERE user_id = $1 AND message_id = $2`,
		self, localID,
	).Scan(&globalID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.EditResult{}, teled.ErrMessageID
		}

		return teled.EditResult{}, gerrors.Wrap(err, "find ref")
	}

	var text string
	if edit.Text != nil {
		text = *edit.Text
	}

	res := teled.EditResult{GlobalID: globalID, SelfLocalID: localID}
	if err := tx.QueryRow(ctx,
		`UPDATE messages
		 SET text = CASE WHEN $5 THEN $1 ELSE text END,
		     entities = CASE WHEN $5 THEN $4 ELSE entities END,
		     reply_markup = $6, edit_date = now()
		 WHERE global_id = $2 AND from_user_id = $3 AND NOT deleted
		 RETURNING date, edit_date,
		           CASE WHEN peer_chat_id IS NOT NULL THEN -peer_chat_id ELSE peer_user_id END`,
		text, globalID, self, edit.Entities, edit.Text != nil, edit.ReplyMarkup,
	).Scan(&res.Date, &res.EditDate, &res.Peer); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.EditResult{}, teled.ErrMessageID // not the sender, or deleted
		}

		return teled.EditResult{}, gerrors.Wrap(err, "update message")
	}

	if res.SelfPts, err = allocatePts(ctx, tx, self, 1); err != nil {
		return teled.EditResult{}, gerrors.Wrap(err, "allocate self")
	}

	if err := logUpdate(ctx, tx, self, res.SelfPts, 1, updEditMessage, &globalID, nil); err != nil {
		return teled.EditResult{}, gerrors.Wrap(err, "log self")
	}

	if res.Recipients, err = copies(ctx, tx, self, globalID); err != nil {
		return teled.EditResult{}, err
	}

	for i := range res.Recipients {
		rc := &res.Recipients[i]
		if rc.Pts, err = allocatePts(ctx, tx, rc.UserID, 1); err != nil {
			return teled.EditResult{}, gerrors.Wrap(err, "allocate peer")
		}

		if err := logUpdate(ctx, tx, rc.UserID, rc.Pts, 1, updEditMessage, &globalID, nil); err != nil {
			return teled.EditResult{}, gerrors.Wrap(err, "log peer")
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.EditResult{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}

// DeleteMessages marks the caller's messages (by local id) deleted, for both
// participants, and allocates a pts covering them to each.
func (db *DB) DeleteMessages(ctx context.Context, self int64, localIDs []int64) (teled.DeleteResult, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.DeleteResult{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var (
		deleted []int64
		peers   = map[int64][]int64{}
		order   []int64
	)

	for _, localID := range localIDs {
		var (
			globalID   int64
			wasDeleted bool
		)

		err := tx.QueryRow(ctx,
			`SELECT r.global_id, m.deleted FROM message_refs r JOIN messages m ON m.global_id = r.global_id
			WHERE r.user_id = $1 AND r.message_id = $2`,
			self, localID,
		).Scan(&globalID, &wasDeleted)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}

		if err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "find ref")
		}

		deleted = append(deleted, localID)

		if wasDeleted {
			continue
		}

		if _, err := tx.Exec(ctx, `UPDATE messages SET deleted = true WHERE global_id = $1`, globalID); err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "delete")
		}

		rows, err := tx.Query(ctx,
			`SELECT user_id, message_id FROM message_refs WHERE global_id = $1 AND user_id <> $2`,
			globalID, self,
		)
		if err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "find peer refs")
		}

		for rows.Next() {
			var peer, peerLocal int64
			if err := rows.Scan(&peer, &peerLocal); err != nil {
				rows.Close()

				return teled.DeleteResult{}, gerrors.Wrap(err, "scan peer ref")
			}

			if _, seen := peers[peer]; !seen {
				order = append(order, peer)
			}

			peers[peer] = append(peers[peer], peerLocal)
		}

		rows.Close()

		if err := rows.Err(); err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "peer refs")
		}
	}

	res := teled.DeleteResult{LocalIDs: deleted, PtsCount: len(deleted)}

	if len(deleted) > 0 {
		if res.Pts, err = allocatePts(ctx, tx, self, len(deleted)); err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "allocate")
		}

		extra := teled.EncodeDeleted(deleted)
		if err := logUpdate(ctx, tx, self, res.Pts, len(deleted), updDelete, nil, extra); err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "log delete")
		}
	}

	for _, peer := range order {
		ids := peers[peer]

		pts, err := allocatePts(ctx, tx, peer, len(ids))
		if err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "allocate peer")
		}

		if err := logUpdate(ctx, tx, peer, pts, len(ids), updDelete, nil, teled.EncodeDeleted(ids)); err != nil {
			return teled.DeleteResult{}, gerrors.Wrap(err, "log peer delete")
		}

		res.Peers = append(res.Peers, teled.PeerDeleted{UserID: peer, LocalIDs: ids, Pts: pts, PtsCount: len(ids)})
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.DeleteResult{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}

// copies returns the other holders of a message with their local ids,
// ordered by user id.
func copies(ctx context.Context, tx pgx.Tx, self, globalID int64) ([]teled.Recipient, error) {
	rows, err := tx.Query(ctx,
		`SELECT user_id, message_id FROM message_refs WHERE global_id = $1 AND user_id <> $2 ORDER BY user_id`,
		globalID, self)
	if err != nil {
		return nil, gerrors.Wrap(err, "copies")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.Recipient, error) {
		var rc teled.Recipient

		err := row.Scan(&rc.UserID, &rc.LocalID)

		return rc, err
	})
	if err != nil {
		return nil, gerrors.Wrap(err, "copies")
	}

	return out, nil
}
