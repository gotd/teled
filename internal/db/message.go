package db

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// Update log types, aliased from the shared contract.
const (
	updNewMessage  = teled.UpdateNew
	updEditMessage = teled.UpdateEdit
	updDelete      = teled.UpdateDelete
	updReadInbox   = teled.UpdateReadInbox
	updReadOutbox  = teled.UpdateReadOutbox
	updPin         = teled.UpdatePin
	updFolder      = teled.UpdateFolder
)

// allocate bumps the per-account local message id and common pts in one step,
// returning the new values. Must run inside the send transaction.
func allocate(ctx context.Context, tx pgx.Tx, userID int64) (localID int64, pts int, err error) {
	err = tx.QueryRow(ctx,
		`UPDATE users SET last_message_id = last_message_id + 1, pts = pts + 1
		 WHERE id = $1 RETURNING last_message_id, pts`, userID,
	).Scan(&localID, &pts)

	return localID, pts, err
}

// allocatePts advances only the common pts by count, returning the new value.
func allocatePts(ctx context.Context, tx pgx.Tx, userID int64, count int) (pts int, err error) {
	err = tx.QueryRow(ctx,
		`UPDATE users SET pts = pts + $2 WHERE id = $1 RETURNING pts`, userID, count,
	).Scan(&pts)

	return pts, err
}

// logUpdate appends an entry to the per-account update log.
func logUpdate(ctx context.Context, tx pgx.Tx, userID int64, pts, ptsCount int, typ string, globalID *int64, extra []byte) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO updates_log (user_id, pts, pts_count, type, global_id, extra)
		 VALUES ($1, $2, $3, $4, $5, $6)`,
		userID, pts, ptsCount, typ, globalID, extra)

	return err
}

// SendMessage persists a DM atomically: the canonical message plus a per-account
// ref (with its own local id and pts) for sender and recipient. Attached media
// is joined back in so the message re-renders in history.
func (db *DB) SendMessage(ctx context.Context, out teled.Outgoing) (teled.SentMessage, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var sent teled.SentMessage

	fromID := out.FromID

	// The recipients: the peer of a private chat, the other members of a
	// group.
	var (
		peerUser, peerChat *int64
		recipients         []int64
	)

	if chatID, ok := teled.PeerChat(out.PeerID); ok {
		peerChat = &chatID

		recipients, err = chatRecipients(ctx, tx, chatID, fromID)
		if err != nil {
			return teled.SentMessage{}, err
		}
	} else {
		peerUser = &out.PeerID
		sent.SelfChat = fromID == out.PeerID

		if !sent.SelfChat {
			recipients = []int64{out.PeerID}
		}
	}

	var replyTo *int64

	if out.ReplyToLocalID != 0 {
		var gid int64

		err := tx.QueryRow(ctx,
			`SELECT global_id FROM message_refs WHERE user_id = $1 AND message_id = $2`,
			fromID, out.ReplyToLocalID,
		).Scan(&gid)

		switch {
		case err == nil:
			replyTo = &gid
		case !errors.Is(err, pgx.ErrNoRows):
			return teled.SentMessage{}, errors.Wrap(err, "find reply")
		}
	}

	var fwdFrom *int64

	var fwdDate *time.Time

	if out.FwdFromUserID != 0 {
		fwdFrom, fwdDate = &out.FwdFromUserID, &out.FwdDate
	}

	if err := tx.QueryRow(ctx,
		`INSERT INTO messages (from_user_id, peer_user_id, peer_chat_id, text, random_id, media_file_id,
		                       entities, reply_to_global_id, fwd_from_user_id, fwd_date, reply_markup, action)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING global_id, date`,
		fromID, peerUser, peerChat, out.Text, out.RandomID, nullable(out.MediaFileID),
		out.Entities, replyTo, fwdFrom, fwdDate, out.ReplyMarkup, out.Action,
	).Scan(&sent.GlobalID, &sent.Date); err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "insert message")
	}

	if err := insertPoll(ctx, tx, sent.GlobalID, out.Poll); err != nil {
		return teled.SentMessage{}, err
	}

	sent.SenderLocalID, sent.SenderPts, err = allocate(ctx, tx, fromID)
	if err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "allocate sender")
	}

	if err := insertRef(ctx, tx, fromID, sent.SenderLocalID, sent.GlobalID, true, false); err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "sender ref")
	}

	if err := logUpdate(ctx, tx, fromID, sent.SenderPts, 1, updNewMessage, &sent.GlobalID, nil); err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "log sender")
	}

	for _, userID := range recipients {
		rc := teled.Recipient{UserID: userID}

		rc.LocalID, rc.Pts, err = allocate(ctx, tx, userID)
		if err != nil {
			return teled.SentMessage{}, errors.Wrap(err, "allocate recipient")
		}

		if err := insertRef(ctx, tx, userID, rc.LocalID, sent.GlobalID, false, true); err != nil {
			return teled.SentMessage{}, errors.Wrap(err, "recipient ref")
		}

		if err := logUpdate(ctx, tx, userID, rc.Pts, 1, updNewMessage, &sent.GlobalID, nil); err != nil {
			return teled.SentMessage{}, errors.Wrap(err, "log recipient")
		}

		key := fromID
		if peerChat != nil {
			key = teled.ChatPeer(*peerChat)
		}

		if rc.FolderPts, err = unarchive(ctx, tx, userID, key); err != nil {
			return teled.SentMessage{}, errors.Wrap(err, "unarchive")
		}

		sent.Recipients = append(sent.Recipients, rc)
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.SentMessage{}, errors.Wrap(err, "commit")
	}

	return sent, nil
}

// chatRecipients returns the members of a group but the sender, who must be
// a member.
func chatRecipients(ctx context.Context, tx pgx.Tx, chatID, fromID int64) ([]int64, error) {
	rows, err := tx.Query(ctx,
		`SELECT user_id FROM chat_members WHERE chat_id = $1 ORDER BY date, user_id`, chatID)
	if err != nil {
		return nil, errors.Wrap(err, "members")
	}

	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, errors.Wrap(err, "members")
	}

	var (
		out    []int64
		member bool
	)

	for _, id := range ids {
		if id == fromID {
			member = true

			continue
		}

		out = append(out, id)
	}

	if !member {
		return nil, teled.ErrChatID
	}

	return out, nil
}

// unarchive brings userID's chat with peer back to the main list, as an
// incoming message does, returning the pts of that move; 0 when the chat was
// not archived.
func unarchive(ctx context.Context, tx pgx.Tx, userID, peer int64) (int, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM dialog_folders WHERE user_id = $1 AND peer = $2`, userID, peer)
	if err != nil {
		return 0, errors.Wrap(err, "delete")
	}

	if tag.RowsAffected() == 0 {
		return 0, nil
	}

	pts, err := allocatePts(ctx, tx, userID, 1)
	if err != nil {
		return 0, errors.Wrap(err, "allocate")
	}

	extra := teled.EncodeFolders([]teled.FolderPeer{{Peer: peer, FolderID: teled.FolderMain}})
	if err := logUpdate(ctx, tx, userID, pts, 1, updFolder, nil, extra); err != nil {
		return 0, errors.Wrap(err, "log")
	}

	return pts, nil
}

func insertRef(ctx context.Context, tx pgx.Tx, userID, localID, globalID int64, out, unread bool) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO message_refs (user_id, message_id, global_id, out, unread)
		 VALUES ($1, $2, $3, $4, $5)`,
		userID, localID, globalID, out, unread)

	return err
}

// messageSelect selects viewer-relative messages ($1 is the viewer), with
// attached media and the viewer's id of the replied message joined in, so a
// message re-renders identically to when it was sent.
const messageSelect = `
SELECT r.message_id, r.out, m.global_id, m.from_user_id, m.text, m.date, m.edit_date, m.random_id,
       CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END AS other,
       m.entities, rr.message_id, m.fwd_from_user_id, m.fwd_date, r.pinned, m.reply_markup, m.action,
       COALESCE(m.topic_id, 0), COALESCE(m.fwd_from_channel_id, 0), COALESCE(m.fwd_channel_post, 0),
       (SELECT jsonb_agg(jsonb_build_object(
                   'user_id', x.user_id, 'emoji', x.reaction, 'my', x.user_id = $1,
                   'date', floor(extract(epoch FROM x.date))::bigint)
               ORDER BY x.date DESC, x.user_id)
        FROM message_reactions x WHERE x.global_id = m.global_id) AS reactions,
       (SELECT p.poll || jsonb_build_object('closed', p.closed, 'votes', COALESCE((
                   SELECT jsonb_agg(jsonb_build_object(
                              'user_id', v.user_id, 'option', v.option, 'my', v.user_id = $1,
                              'date', floor(extract(epoch FROM v.date))::bigint)
                          ORDER BY v.date DESC, v.user_id, v.option)
                   FROM poll_votes v WHERE v.global_id = p.global_id), '[]'::jsonb))
        FROM polls p WHERE p.global_id = m.global_id) AS poll,
       f.id, f.owner_user_id, f.access_hash, f.object_key, f.size, f.mime, f.sha256, f.file_reference, f.kind, f.created_at
FROM message_refs r
JOIN messages m ON m.global_id = r.global_id
LEFT JOIN files f ON f.id = m.media_file_id
LEFT JOIN message_refs rr ON rr.user_id = $1 AND rr.global_id = m.reply_to_global_id
`

// historySelect selects the conversation of $1 with $2.
const historySelect = messageSelect + `WHERE r.user_id = $1 AND NOT m.deleted
  AND (CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END) = $2`

// nullable maps a zero id to NULL.
func nullable(id int64) *int64 {
	if id == 0 {
		return nil
	}

	return &id
}

func scanMessage(rows pgx.Rows) (teled.Message, error) {
	var (
		m        teled.Message
		editDate *time.Time
		replyTo  *int64
		fwdFrom  *int64
		fwdDate  *time.Time
		// reactions is a JSON array of reactionRow, NULL when none.
		reactions []byte
		// poll is a pollRow, NULL when none.
		poll []byte
		// Nullable media columns: a LEFT JOIN miss yields all NULLs.
		fileID    *int64
		ownerID   *int64
		accessH   *int64
		objectKey *string
		size      *int64
		mime      *string
		kind      *string
		createdAt *time.Time
		sha       []byte
		fileRef   []byte
	)

	if err := rows.Scan(
		&m.LocalID, &m.Out, &m.GlobalID, &m.FromUserID, &m.Text, &m.Date, &editDate, &m.RandomID, &m.Peer,
		&m.Entities, &replyTo, &fwdFrom, &fwdDate, &m.Pinned, &m.ReplyMarkup, &m.Action, &m.TopicID,
		&m.FwdFromChannelID, &m.FwdChannelPost, &reactions, &poll,
		&fileID, &ownerID, &accessH, &objectKey, &size, &mime, &sha, &fileRef, &kind, &createdAt,
	); err != nil {
		return teled.Message{}, err
	}

	if editDate != nil {
		m.EditDate = *editDate
	}

	if len(reactions) > 0 {
		var rows []reactionRow
		if err := json.Unmarshal(reactions, &rows); err != nil {
			return teled.Message{}, errors.Wrap(err, "reactions")
		}

		for _, r := range rows {
			m.Reactions = append(m.Reactions, teled.Reaction{
				UserID: r.UserID, Emoji: r.Emoji, Date: time.Unix(r.Date, 0), My: r.My,
			})
		}
	}

	if len(poll) > 0 {
		var row pollRow
		if err := json.Unmarshal(poll, &row); err != nil {
			return teled.Message{}, errors.Wrap(err, "poll")
		}

		m.Poll = row.poll()
	}

	m.ReplyToLocalID = deref(replyTo)
	m.FwdFromUserID = deref(fwdFrom)
	m.FwdDate = deref(fwdDate)

	if fileID != nil {
		m.Media = &teled.File{
			ID:            *fileID,
			OwnerUserID:   deref(ownerID),
			AccessHash:    deref(accessH),
			ObjectKey:     deref(objectKey),
			Size:          deref(size),
			Mime:          deref(mime),
			SHA256:        sha,
			FileReference: fileRef,
			Kind:          deref(kind),
			CreatedAt:     deref(createdAt),
		}
	}

	return m, nil
}

// reactionRow is one element of messageSelect's reactions column.
type reactionRow struct {
	UserID int64  `json:"user_id"`
	Emoji  string `json:"emoji"`
	Date   int64  `json:"date"`
	My     bool   `json:"my"`
}

// deref returns the pointed-to value or the zero value for nil.
func deref[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}

	return *p
}

// GetHistory returns up to limit messages between self and peer, newest first.
// When offsetID > 0 only messages with a smaller local id are returned.
func (db *DB) GetHistory(ctx context.Context, self, peer, offsetID int64, limit int) ([]teled.Message, error) {
	q := historySelect
	args := []any{self, peer}

	if offsetID > 0 {
		q += " AND r.message_id < $3"

		args = append(args, offsetID)
	}

	q += " ORDER BY r.message_id DESC LIMIT " + strconv.Itoa(limit)

	rows, err := db.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, errors.Wrap(err, "query")
	}
	defer rows.Close()

	var msgs []teled.Message

	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, errors.Wrap(err, "scan")
		}

		msgs = append(msgs, m)
	}

	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "rows")
	}

	return msgs, nil
}

// GetHistoryAfter returns up to limit messages between self and peer with a
// local id greater than minID, oldest first.
func (db *DB) GetHistoryAfter(ctx context.Context, self, peer, minID int64, limit int) ([]teled.Message, error) {
	q := historySelect + " AND r.message_id > $3 ORDER BY r.message_id ASC LIMIT " + strconv.Itoa(limit)

	rows, err := db.pool.Query(ctx, q, self, peer, minID)
	if err != nil {
		return nil, errors.Wrap(err, "query")
	}
	defer rows.Close()

	var msgs []teled.Message

	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, errors.Wrap(err, "scan")
		}

		msgs = append(msgs, m)
	}

	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "rows")
	}

	return msgs, nil
}

// SearchMessages returns the caller's messages with peer whose text matches
// query (case-insensitive substring), newest first, up to limit.
func (db *DB) SearchMessages(ctx context.Context, self, peer int64, query string, limit int) ([]teled.Message, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}

	if limit <= 0 || limit > 100 {
		limit = 100
	}

	q := historySelect + " AND m.text ILIKE $3 ORDER BY r.message_id DESC LIMIT " + strconv.Itoa(limit)

	rows, err := db.pool.Query(ctx, q, self, peer, "%"+query+"%")
	if err != nil {
		return nil, errors.Wrap(err, "query")
	}
	defer rows.Close()

	var msgs []teled.Message

	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, errors.Wrap(err, "scan")
		}

		msgs = append(msgs, m)
	}

	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "rows")
	}

	return msgs, nil
}
