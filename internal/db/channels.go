package db

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

const channelColumns = `c.id, c.access_hash, c.title, c.about, COALESCE(c.username, ''), c.megagroup, c.forum,
       COALESCE(c.linked_chat_id, 0), c.creator_id, c.date, c.pts, c.top_message_id,
       (SELECT count(*) FROM channel_members x WHERE x.channel_id = c.id)`

func scanChannel(row pgx.Row) (teled.Channel, error) {
	var c teled.Channel

	err := row.Scan(&c.ID, &c.AccessHash, &c.Title, &c.About, &c.Username, &c.Megagroup, &c.Forum, &c.LinkedChatID, &c.CreatorID,
		&c.Date, &c.Pts, &c.TopMessageID, &c.Members)

	return c, err
}

// channel reads a channel; ErrChannelID when it does not exist.
func channel(ctx context.Context, q querier, id int64) (teled.Channel, error) {
	c, err := scanChannel(q.QueryRow(ctx, `SELECT `+channelColumns+` FROM channels c WHERE c.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return teled.Channel{}, teled.ErrChannelID
	}

	if err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "channel")
	}

	return c, nil
}

// CreateChannel creates a broadcast channel or a supergroup.
func (db *DB) CreateChannel(ctx context.Context, creatorID int64, title, about string, megagroup bool) (teled.Channel, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var id int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO channels (access_hash, title, about, megagroup, creator_id) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		genAccessHash(), title, about, megagroup, creatorID,
	).Scan(&id); err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "insert channel")
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO channel_members (channel_id, user_id, inviter_id, role) VALUES ($1, $2, $2, $3)`,
		id, creatorID, teled.RoleCreator,
	); err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "insert creator")
	}

	c, err := channel(ctx, tx, id)
	if err != nil {
		return teled.Channel{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "commit")
	}

	return c, nil
}

// ChannelByID returns a channel.
func (db *DB) ChannelByID(ctx context.Context, id int64) (teled.Channel, bool, error) {
	c, err := channel(ctx, db.pool, id)
	if errors.Is(err, teled.ErrChannelID) {
		return teled.Channel{}, false, nil
	}

	if err != nil {
		return teled.Channel{}, false, err
	}

	return c, true, nil
}

// ChannelsByIDs returns the channels that exist among ids.
func (db *DB) ChannelsByIDs(ctx context.Context, ids []int64) ([]teled.Channel, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+channelColumns+` FROM channels c WHERE c.id = ANY($1) ORDER BY c.id`, ids)
	if err != nil {
		return nil, gerrors.Wrap(err, "channels")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.Channel, error) { return scanChannel(row) })
	if err != nil {
		return nil, gerrors.Wrap(err, "channels")
	}

	return out, nil
}

// ChannelByUsername returns a public channel.
func (db *DB) ChannelByUsername(ctx context.Context, username string) (teled.Channel, bool, error) {
	c, err := scanChannel(db.pool.QueryRow(ctx,
		`SELECT `+channelColumns+` FROM channels c WHERE lower(c.username) = lower($1)`, username))
	if errors.Is(err, pgx.ErrNoRows) {
		return teled.Channel{}, false, nil
	}

	if err != nil {
		return teled.Channel{}, false, gerrors.Wrap(err, "channel by username")
	}

	return c, true, nil
}

// EditChannel changes the title, the description or the username.
func (db *DB) EditChannel(ctx context.Context, id int64, title, about, username *string) (teled.Channel, error) {
	var name *string
	if username != nil && *username != "" {
		name = username
	}

	tag, err := db.pool.Exec(ctx, `
UPDATE channels SET title = COALESCE($2, title), about = COALESCE($3, about),
                    username = CASE WHEN $4 THEN $5 ELSE username END
WHERE id = $1`, id, title, about, username != nil, name)
	if err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "update channel")
	}

	if tag.RowsAffected() == 0 {
		return teled.Channel{}, teled.ErrChannelID
	}

	return channel(ctx, db.pool, id)
}

const memberColumns = `user_id, inviter_id, role, date, read_inbox_max_id, read_outbox_max_id`

func scanMember(row pgx.Row) (teled.ChannelMember, error) {
	var m teled.ChannelMember

	err := row.Scan(&m.UserID, &m.InviterID, &m.Role, &m.Date, &m.ReadInboxMaxID, &m.ReadOutboxMaxID)

	return m, err
}

// ChannelMember returns a member of a channel.
func (db *DB) ChannelMember(ctx context.Context, channelID, userID int64) (teled.ChannelMember, bool, error) {
	m, err := scanMember(db.pool.QueryRow(ctx,
		`SELECT `+memberColumns+` FROM channel_members WHERE channel_id = $1 AND user_id = $2`, channelID, userID))
	if errors.Is(err, pgx.ErrNoRows) {
		return teled.ChannelMember{}, false, nil
	}

	if err != nil {
		return teled.ChannelMember{}, false, gerrors.Wrap(err, "channel member")
	}

	return m, true, nil
}

// ChannelMembers returns members by join date.
func (db *DB) ChannelMembers(ctx context.Context, channelID int64, offset, limit int) ([]teled.ChannelMember, error) {
	if _, err := channel(ctx, db.pool, channelID); err != nil {
		return nil, err
	}

	rows, err := db.pool.Query(ctx, `SELECT `+memberColumns+` FROM channel_members WHERE channel_id = $1
ORDER BY date, user_id OFFSET $2 LIMIT $3`, channelID, offset, limit)
	if err != nil {
		return nil, gerrors.Wrap(err, "channel members")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.ChannelMember, error) { return scanMember(row) })
	if err != nil {
		return nil, gerrors.Wrap(err, "channel members")
	}

	return out, nil
}

// JoinChannel adds a member who has read everything sent so far.
func (db *DB) JoinChannel(ctx context.Context, channelID, userID, inviterID int64) (teled.ChannelMember, error) {
	m, err := scanMember(db.pool.QueryRow(ctx, `
INSERT INTO channel_members (channel_id, user_id, inviter_id, role, read_inbox_max_id)
SELECT id, $2, $3, $4, top_message_id FROM channels WHERE id = $1
ON CONFLICT DO NOTHING
RETURNING `+memberColumns, channelID, userID, inviterID, teled.RoleMember))
	if !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			return teled.ChannelMember{}, gerrors.Wrap(err, "join")
		}

		return m, nil
	}

	if _, err := channel(ctx, db.pool, channelID); err != nil {
		return teled.ChannelMember{}, err
	}

	return teled.ChannelMember{}, teled.ErrChatMember
}

// LeaveChannel removes a member.
func (db *DB) LeaveChannel(ctx context.Context, channelID, userID int64) error {
	tag, err := db.pool.Exec(ctx, `DELETE FROM channel_members WHERE channel_id = $1 AND user_id = $2`, channelID, userID)
	if err != nil {
		return gerrors.Wrap(err, "leave")
	}

	if tag.RowsAffected() == 0 {
		return teled.ErrNotMember
	}

	return nil
}

// ChannelDialogs returns the channels userID is a member of.
func (db *DB) ChannelDialogs(ctx context.Context, userID int64) ([]teled.ChannelDialog, error) {
	rows, err := db.pool.Query(ctx, `
SELECT `+channelColumns+`, mb.user_id, mb.inviter_id, mb.role, mb.date, mb.read_inbox_max_id, mb.read_outbox_max_id,
       COALESCE(top.channel_msg_id, 0), COALESCE(top.date, c.date),
       (SELECT count(*) FROM messages u WHERE u.peer_channel_id = c.id AND NOT u.deleted
          AND u.from_user_id <> $1 AND u.channel_msg_id > `+readInbox("u", "mb")+`)
FROM channel_members mb
JOIN channels c ON c.id = mb.channel_id
LEFT JOIN LATERAL (SELECT t.channel_msg_id, t.date FROM messages t
                   WHERE t.peer_channel_id = c.id AND NOT t.deleted
                   ORDER BY t.channel_msg_id DESC LIMIT 1) top ON true
WHERE mb.user_id = $1
ORDER BY c.id`, userID)
	if err != nil {
		return nil, gerrors.Wrap(err, "channel dialogs")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.ChannelDialog, error) {
		var (
			d teled.ChannelDialog
			c = &d.Channel
			m = &d.Member
		)

		err := row.Scan(&c.ID, &c.AccessHash, &c.Title, &c.About, &c.Username, &c.Megagroup, &c.Forum, &c.LinkedChatID, &c.CreatorID,
			&c.Date, &c.Pts, &c.TopMessageID, &c.Members,
			&m.UserID, &m.InviterID, &m.Role, &m.Date, &m.ReadInboxMaxID, &m.ReadOutboxMaxID,
			&d.TopMessageID, &d.TopDate, &d.UnreadCount)

		return d, err
	})
	if err != nil {
		return nil, gerrors.Wrap(err, "channel dialogs")
	}

	return out, nil
}

// logChannel bumps the channel's pts by n and logs the change.
func logChannel(ctx context.Context, tx pgx.Tx, channelID int64, typ string, globalID *int64, extra []byte, n int) (int, error) {
	var pts int
	if err := tx.QueryRow(ctx, `UPDATE channels SET pts = pts + $2 WHERE id = $1 RETURNING pts`, channelID, n).Scan(&pts); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, teled.ErrChannelID
		}

		return 0, gerrors.Wrap(err, "bump pts")
	}

	if _, err := tx.Exec(ctx,
		`INSERT INTO channel_updates_log (channel_id, pts, pts_count, type, global_id, extra) VALUES ($1, $2, $3, $4, $5, $6)`,
		channelID, pts, n, typ, globalID, extra,
	); err != nil {
		return 0, gerrors.Wrap(err, "log")
	}

	return pts, nil
}

// readInbox is the SQL for the newest message of m's topic the member mb
// has read: of the topic, or of the whole channel.
func readInbox(m, mb string) string {
	return `GREATEST(` + mb + `.read_inbox_max_id, COALESCE((SELECT tr.read_inbox_max_id FROM channel_topic_reads tr
    WHERE tr.channel_id = ` + m + `.peer_channel_id AND tr.topic_id = COALESCE(` + m + `.topic_id, 1)
      AND tr.user_id = ` + mb + `.user_id), 0))`
}

// newTopic is a topic started by the message being sent.
type newTopic struct {
	title     string
	iconColor int
}

// SendChannelMessage persists a message with the channel's next id and pts.
func (db *DB) SendChannelMessage(ctx context.Context, out teled.ChannelOutgoing) (teled.ChannelSent, error) {
	return db.sendChannel(ctx, out, nil)
}

// CreateTopic posts the topicCreate message and starts a topic with its id.
func (db *DB) CreateTopic(ctx context.Context, out teled.ChannelOutgoing, title string, iconColor int) (teled.ChannelSent, error) {
	return db.sendChannel(ctx, out, &newTopic{title: title, iconColor: iconColor})
}

// sendChannel persists a message, starting a topic with it unless topic is
// nil.
func (db *DB) sendChannel(ctx context.Context, out teled.ChannelOutgoing, topic *newTopic) (teled.ChannelSent, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ChannelSent{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var member bool
	if err := tx.QueryRow(ctx,
		`SELECT true FROM channel_members WHERE channel_id = $1 AND user_id = $2`, out.ChannelID, out.FromID,
	).Scan(&member); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := channel(ctx, tx, out.ChannelID); err != nil {
				return teled.ChannelSent{}, err
			}

			return teled.ChannelSent{}, teled.ErrNotMember
		}

		return teled.ChannelSent{}, gerrors.Wrap(err, "member")
	}

	var (
		sent  teled.ChannelSent
		forum bool
	)
	if err := tx.QueryRow(ctx,
		`UPDATE channels SET top_message_id = top_message_id + 1 WHERE id = $1 RETURNING top_message_id, forum`, out.ChannelID,
	).Scan(&sent.ID, &forum); err != nil {
		return teled.ChannelSent{}, gerrors.Wrap(err, "next id")
	}

	if topic != nil {
		out.TopicID = sent.ID

		if _, err := tx.Exec(ctx,
			`INSERT INTO channel_topics (channel_id, id, title, icon_color, creator_id) VALUES ($1, $2, $3, $4, $5)`,
			out.ChannelID, sent.ID, topic.title, topic.iconColor, out.FromID,
		); err != nil {
			return teled.ChannelSent{}, gerrors.Wrap(err, "insert topic")
		}
	}

	var fwdDate *time.Time
	if out.FwdFromUserID != 0 || out.FwdFromChannelID != 0 {
		fwdDate = &out.FwdDate
	}

	if err := tx.QueryRow(ctx, `
INSERT INTO messages (from_user_id, peer_channel_id, channel_msg_id, text, random_id, media_file_id, entities,
                      reply_to_global_id, fwd_from_user_id, fwd_date, reply_markup, action, topic_id,
                      fwd_from_channel_id, fwd_channel_post)
VALUES ($1, $2, $3, $4, $5, $6, $7,
        (SELECT global_id FROM messages WHERE peer_channel_id = $2 AND channel_msg_id = $8), $9, $10, $11, $12, $13,
        $14, $15)
RETURNING global_id, date`,
		out.FromID, out.ChannelID, sent.ID, out.Text, out.RandomID, nullable(out.MediaFileID), out.Entities,
		out.ReplyToID, nullable(out.FwdFromUserID), fwdDate, out.ReplyMarkup, out.Action, nullable(out.TopicID),
		nullable(out.FwdFromChannelID), nullable(out.FwdChannelPost),
	).Scan(&sent.GlobalID, &sent.Date); err != nil {
		return teled.ChannelSent{}, gerrors.Wrap(err, "insert message")
	}

	if err := insertPoll(ctx, tx, sent.GlobalID, out.Poll); err != nil {
		return teled.ChannelSent{}, err
	}

	// Posting reads what came before: in a forum, only the topic.
	if forum {
		_, err = tx.Exec(ctx, `
INSERT INTO channel_topic_reads (channel_id, topic_id, user_id, read_inbox_max_id)
SELECT channel_id, id, $3, $4 FROM channel_topics WHERE channel_id = $1 AND id = $2
ON CONFLICT (channel_id, topic_id, user_id) DO UPDATE SET read_inbox_max_id = excluded.read_inbox_max_id`,
			out.ChannelID, topicKey(out.TopicID), out.FromID, sent.ID)
	} else {
		_, err = tx.Exec(ctx, `UPDATE channel_members SET read_inbox_max_id = $3 WHERE channel_id = $1 AND user_id = $2`,
			out.ChannelID, out.FromID, sent.ID)
	}

	if err != nil {
		return teled.ChannelSent{}, gerrors.Wrap(err, "read own")
	}

	if sent.Pts, err = logChannel(ctx, tx, out.ChannelID, teled.UpdateNew, &sent.GlobalID,
		teled.EncodeDeleted([]int64{sent.ID}), 1); err != nil {
		return teled.ChannelSent{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ChannelSent{}, gerrors.Wrap(err, "commit")
	}

	return sent, nil
}

// channelSelect selects channel messages ($1 is the viewer, $2 the channel)
// in the columns of messageSelect.
const channelSelect = `
SELECT m.channel_msg_id, m.from_user_id = $1, m.global_id, m.from_user_id, m.text, m.date, m.edit_date, m.random_id,
       -1000000000000 - m.peer_channel_id,
       m.entities, rr.channel_msg_id, m.fwd_from_user_id, m.fwd_date, m.pinned, m.reply_markup, m.action,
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
FROM messages m
LEFT JOIN files f ON f.id = m.media_file_id
LEFT JOIN messages rr ON rr.global_id = m.reply_to_global_id
WHERE m.peer_channel_id = $2 AND NOT m.deleted `

// channelQuery reads channel messages.
func (db *DB) channelQuery(ctx context.Context, channelID int64, where string, args ...any) ([]teled.Message, error) {
	c, err := channel(ctx, db.pool, channelID)
	if err != nil {
		return nil, err
	}

	rows, err := db.pool.Query(ctx, channelSelect+where, args...)
	if err != nil {
		return nil, gerrors.Wrap(err, "query")
	}

	defer rows.Close()

	var out []teled.Message

	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, gerrors.Wrap(err, "scan")
		}

		m.Post = !c.Megagroup
		m.Forum = c.Forum
		out = append(out, m)
	}

	if err := rows.Err(); err != nil {
		return nil, gerrors.Wrap(err, "rows")
	}

	return out, nil
}

func limitClause(limit int) string {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}

	return " LIMIT " + strconv.Itoa(limit)
}

// inTopic keeps the messages of the topic $4, any topic for 0.
const inTopic = ` AND ($4 = 0 OR COALESCE(m.topic_id, 1) = $4)`

// ChannelHistory returns messages newest first, older than offsetID.
func (db *DB) ChannelHistory(ctx context.Context, self, channelID, topicID, offsetID int64, limit int) ([]teled.Message, error) {
	return db.channelQuery(ctx, channelID,
		`AND ($3 <= 0 OR m.channel_msg_id < $3)`+inTopic+` ORDER BY m.channel_msg_id DESC`+limitClause(limit),
		self, channelID, offsetID, topicID)
}

// ChannelHistoryAfter returns messages newer than minID, oldest first.
func (db *DB) ChannelHistoryAfter(ctx context.Context, self, channelID, topicID, minID int64, limit int) ([]teled.Message, error) {
	return db.channelQuery(ctx, channelID,
		`AND m.channel_msg_id > $3`+inTopic+` ORDER BY m.channel_msg_id`+limitClause(limit), self, channelID, minID, topicID)
}

// SearchChannel returns messages whose text matches query.
func (db *DB) SearchChannel(ctx context.Context, self, channelID int64, query string, limit int) ([]teled.Message, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, nil
	}

	return db.channelQuery(ctx, channelID,
		`AND m.text ILIKE $3 ORDER BY m.channel_msg_id DESC`+limitClause(limit), self, channelID, "%"+query+"%")
}

// ChannelPinned returns the pinned messages.
func (db *DB) ChannelPinned(ctx context.Context, self, channelID int64, limit int) ([]teled.Message, error) {
	return db.channelQuery(ctx, channelID, `AND m.pinned ORDER BY m.channel_msg_id DESC`+limitClause(limit), self, channelID)
}

// ChannelMessages returns the messages among ids.
func (db *DB) ChannelMessages(ctx context.Context, self, channelID int64, ids []int64) ([]teled.Message, error) {
	return db.channelQuery(ctx, channelID, `AND m.channel_msg_id = ANY($3) ORDER BY m.channel_msg_id DESC`, self, channelID, ids)
}

// changeChannel runs f on a live message in a transaction.
func (db *DB) changeChannel(ctx context.Context, channelID, id int64, f func(tx pgx.Tx, globalID int64) error) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var globalID int64
	if err := tx.QueryRow(ctx,
		`SELECT global_id FROM messages WHERE peer_channel_id = $1 AND channel_msg_id = $2 AND NOT deleted FOR UPDATE`,
		channelID, id,
	).Scan(&globalID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.ErrMessageID
		}

		return gerrors.Wrap(err, "message")
	}

	if err := f(tx, globalID); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return gerrors.Wrap(err, "commit")
	}

	return nil
}

// EditChannelMessage applies an edit.
func (db *DB) EditChannelMessage(ctx context.Context, channelID, id int64, edit teled.MessageEdit) (teled.ChannelChange, error) {
	c := teled.ChannelChange{PtsCount: 1, IDs: []int64{id}}

	err := db.changeChannel(ctx, channelID, id, func(tx pgx.Tx, globalID int64) error {
		if _, err := tx.Exec(ctx, `
UPDATE messages SET text = CASE WHEN $2 THEN $3 ELSE text END,
                    entities = CASE WHEN $2 THEN $4 ELSE entities END,
                    reply_markup = $5, edit_date = now()
WHERE global_id = $1`, globalID, edit.Text != nil, edit.Text, edit.Entities, edit.ReplyMarkup); err != nil {
			return gerrors.Wrap(err, "edit")
		}

		var err error

		c.Pts, err = logChannel(ctx, tx, channelID, teled.UpdateEdit, &globalID, teled.EncodeDeleted(c.IDs), 1)

		return err
	})

	return c, err
}

// DeleteChannelMessages deletes the messages among ids.
func (db *DB) DeleteChannelMessages(ctx context.Context, channelID int64, ids []int64) (teled.ChannelChange, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ChannelChange{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	c, err := channel(ctx, tx, channelID)
	if err != nil {
		return teled.ChannelChange{}, err
	}

	rows, err := tx.Query(ctx, `
UPDATE messages SET deleted = true
WHERE peer_channel_id = $1 AND channel_msg_id = ANY($2) AND NOT deleted
RETURNING channel_msg_id`, channelID, ids)
	if err != nil {
		return teled.ChannelChange{}, gerrors.Wrap(err, "delete")
	}

	deleted, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return teled.ChannelChange{}, gerrors.Wrap(err, "delete")
	}

	if len(deleted) == 0 {
		return teled.ChannelChange{Pts: c.Pts}, nil
	}

	res := teled.ChannelChange{PtsCount: len(deleted), IDs: deleted}
	if res.Pts, err = logChannel(ctx, tx, channelID, teled.UpdateDelete, nil, teled.EncodeDeleted(deleted), len(deleted)); err != nil {
		return teled.ChannelChange{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ChannelChange{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}

// PinChannelMessage pins or unpins a message.
func (db *DB) PinChannelMessage(ctx context.Context, channelID, id int64, pinned bool) (teled.ChannelChange, error) {
	c := teled.ChannelChange{PtsCount: 1, IDs: []int64{id}}

	err := db.changeChannel(ctx, channelID, id, func(tx pgx.Tx, globalID int64) error {
		if _, err := tx.Exec(ctx, `UPDATE messages SET pinned = $2 WHERE global_id = $1`, globalID, pinned); err != nil {
			return gerrors.Wrap(err, "pin")
		}

		var err error

		c.Pts, err = logChannel(ctx, tx, channelID, teled.UpdatePin, nil,
			teled.EncodePinned(teled.ChannelPeer(channelID), c.IDs, pinned), 1)

		return err
	})

	return c, err
}

// SetChannelReaction sets or removes a member's reaction.
func (db *DB) SetChannelReaction(ctx context.Context, channelID, id, userID int64, emoji string) error {
	return db.changeChannel(ctx, channelID, id, func(tx pgx.Tx, globalID int64) error {
		var err error
		if emoji == "" {
			_, err = tx.Exec(ctx, `DELETE FROM message_reactions WHERE global_id = $1 AND user_id = $2`, globalID, userID)
		} else {
			_, err = tx.Exec(ctx, `
INSERT INTO message_reactions (global_id, user_id, reaction) VALUES ($1, $2, $3)
ON CONFLICT (global_id, user_id) DO UPDATE SET reaction = excluded.reaction, date = now()`, globalID, userID, emoji)
		}

		if err != nil {
			return gerrors.Wrap(err, "reaction")
		}

		return nil
	})
}

// ReadChannel marks the channel read by a member up to maxID.
func (db *DB) ReadChannel(ctx context.Context, channelID, userID, maxID int64) (teled.ChannelRead, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	c, err := channel(ctx, tx, channelID)
	if err != nil {
		return teled.ChannelRead{}, err
	}

	var prev int64
	if err := tx.QueryRow(ctx,
		`SELECT read_inbox_max_id FROM channel_members WHERE channel_id = $1 AND user_id = $2 FOR UPDATE`, channelID, userID,
	).Scan(&prev); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.ChannelRead{}, teled.ErrNotMember
		}

		return teled.ChannelRead{}, gerrors.Wrap(err, "member")
	}

	maxID = min(maxID, c.TopMessageID)
	res := teled.ChannelRead{MaxID: max(prev, maxID)}

	if _, err := tx.Exec(ctx,
		`UPDATE channel_members SET read_inbox_max_id = $3 WHERE channel_id = $1 AND user_id = $2`, channelID, userID, res.MaxID,
	); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "read")
	}

	rows, err := tx.Query(ctx, `
WITH read AS (
    SELECT from_user_id, max(channel_msg_id) AS max_id FROM messages
    WHERE peer_channel_id = $1 AND NOT deleted AND from_user_id <> $2
      AND channel_msg_id > $3 AND channel_msg_id <= $4
    GROUP BY from_user_id
)
UPDATE channel_members mb SET read_outbox_max_id = read.max_id
FROM read
WHERE mb.channel_id = $1 AND mb.user_id = read.from_user_id AND mb.read_outbox_max_id < read.max_id
RETURNING mb.user_id, read.max_id`, channelID, userID, prev, maxID)
	if err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "receipts")
	}

	res.Receipts, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.Receipt, error) {
		var r teled.Receipt

		err := row.Scan(&r.UserID, &r.MaxID)

		return r, err
	})
	if err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "receipts")
	}

	slicesSortReceipts(res.Receipts)

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM messages WHERE peer_channel_id = $1 AND NOT deleted
AND from_user_id <> $2 AND channel_msg_id > $3`, channelID, userID, res.MaxID).Scan(&res.UnreadCount); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "unread")
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}

// ChannelDifference returns the log entries after sincePts.
func (db *DB) ChannelDifference(ctx context.Context, channelID int64, sincePts, limit int) ([]teled.UpdateLogEntry, int, error) {
	c, err := channel(ctx, db.pool, channelID)
	if err != nil {
		return nil, 0, err
	}

	rows, err := db.pool.Query(ctx, `SELECT pts, pts_count, type, global_id, extra, date FROM channel_updates_log
WHERE channel_id = $1 AND pts > $2 ORDER BY pts`+limitClause(limit), channelID, sincePts)
	if err != nil {
		return nil, 0, gerrors.Wrap(err, "query")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.UpdateLogEntry, error) {
		var e teled.UpdateLogEntry

		err := row.Scan(&e.Pts, &e.PtsCount, &e.Type, &e.GlobalID, &e.Extra, &e.Date)

		return e, err
	})
	if err != nil {
		return nil, 0, gerrors.Wrap(err, "scan")
	}

	return out, c.Pts, nil
}

func slicesSortReceipts(r []teled.Receipt) {
	slices.SortFunc(r, func(a, b teled.Receipt) int { return cmp.Compare(a.UserID, b.UserID) })
}
