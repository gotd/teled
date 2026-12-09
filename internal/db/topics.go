package db

import (
	"context"
	"errors"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// topicKey is the topic of a message: General when it has none.
func topicKey(topic int64) int64 {
	if topic == 0 {
		return teled.GeneralTopicID
	}

	return topic
}

// SetForum turns a supergroup into a forum or back.
func (db *DB) SetForum(ctx context.Context, channelID int64, forum bool) (teled.Channel, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `UPDATE channels SET forum = $2 WHERE id = $1`, channelID, forum)
	if err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "update channel")
	}

	if tag.RowsAffected() == 0 {
		return teled.Channel{}, teled.ErrChannelID
	}

	if forum {
		if _, err := tx.Exec(ctx, `
INSERT INTO channel_topics (channel_id, id, title, creator_id)
SELECT id, $2, 'General', creator_id FROM channels WHERE id = $1
ON CONFLICT DO NOTHING`, channelID, teled.GeneralTopicID); err != nil {
			return teled.Channel{}, gerrors.Wrap(err, "general topic")
		}
	}

	c, err := channel(ctx, tx, channelID)
	if err != nil {
		return teled.Channel{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.Channel{}, gerrors.Wrap(err, "commit")
	}

	return c, nil
}

// EditTopic changes the title of a topic or closes it.
func (db *DB) EditTopic(ctx context.Context, channelID, topicID int64, title *string, closed *bool) error {
	tag, err := db.pool.Exec(ctx, `
UPDATE channel_topics SET title = COALESCE($3, title), closed = COALESCE($4, closed)
WHERE channel_id = $1 AND id = $2`, channelID, topicID, title, closed)
	if err != nil {
		return gerrors.Wrap(err, "update topic")
	}

	if tag.RowsAffected() > 0 {
		return nil
	}

	if _, err := channel(ctx, db.pool, channelID); err != nil {
		return err
	}

	return teled.ErrTopicID
}

// Topics returns the topics of a forum, those with the newest message first.
func (db *DB) Topics(ctx context.Context, self, channelID int64) ([]teled.Topic, error) {
	if _, err := channel(ctx, db.pool, channelID); err != nil {
		return nil, err
	}

	rows, err := db.pool.Query(ctx, `
SELECT t.id, t.title, t.icon_color, t.creator_id, t.date, t.closed,
       COALESCE(top.channel_msg_id, 0), COALESCE(top.date, t.date),
       r.inbox, COALESCE(tr.read_outbox_max_id, 0),
       (SELECT count(*) FROM messages u WHERE u.peer_channel_id = t.channel_id AND NOT u.deleted
          AND COALESCE(u.topic_id, 1) = t.id AND u.from_user_id <> $1 AND u.channel_msg_id > r.inbox)
FROM channel_topics t
LEFT JOIN channel_members mb ON mb.channel_id = t.channel_id AND mb.user_id = $1
LEFT JOIN channel_topic_reads tr ON tr.channel_id = t.channel_id AND tr.topic_id = t.id AND tr.user_id = $1
CROSS JOIN LATERAL (SELECT GREATEST(COALESCE(mb.read_inbox_max_id, 0), COALESCE(tr.read_inbox_max_id, 0)) AS inbox) r
LEFT JOIN LATERAL (SELECT x.channel_msg_id, x.date FROM messages x
                   WHERE x.peer_channel_id = t.channel_id AND NOT x.deleted AND COALESCE(x.topic_id, 1) = t.id
                   ORDER BY x.channel_msg_id DESC LIMIT 1) top ON true
WHERE t.channel_id = $2
ORDER BY 7 DESC, t.id DESC`, self, channelID)
	if err != nil {
		return nil, gerrors.Wrap(err, "topics")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.Topic, error) {
		var t teled.Topic

		err := row.Scan(&t.ID, &t.Title, &t.IconColor, &t.CreatorID, &t.Date, &t.Closed,
			&t.TopMessageID, &t.TopDate, &t.ReadInboxMaxID, &t.ReadOutboxMaxID, &t.UnreadCount)

		return t, err
	})
	if err != nil {
		return nil, gerrors.Wrap(err, "topics")
	}

	return out, nil
}

// ReadTopic marks a topic read by a member up to maxID.
func (db *DB) ReadTopic(ctx context.Context, channelID, topicID, userID, maxID int64) (teled.ChannelRead, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	c, err := channel(ctx, tx, channelID)
	if err != nil {
		return teled.ChannelRead{}, err
	}

	var memberRead int64
	if err := tx.QueryRow(ctx,
		`SELECT read_inbox_max_id FROM channel_members WHERE channel_id = $1 AND user_id = $2 FOR UPDATE`, channelID, userID,
	).Scan(&memberRead); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.ChannelRead{}, teled.ErrNotMember
		}

		return teled.ChannelRead{}, gerrors.Wrap(err, "member")
	}

	// A forum topic, or outside a forum the first message of a thread.
	var exists bool
	if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM channel_topics WHERE channel_id = $1 AND id = $2)
    OR (NOT $3 AND EXISTS (SELECT 1 FROM messages WHERE peer_channel_id = $1 AND channel_msg_id = $2))`,
		channelID, topicID, c.Forum).Scan(&exists); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "topic")
	}

	if !exists {
		return teled.ChannelRead{}, teled.ErrTopicID
	}

	var topicRead int64
	if err := tx.QueryRow(ctx, `
SELECT COALESCE(max(read_inbox_max_id), 0) FROM channel_topic_reads
WHERE channel_id = $1 AND topic_id = $2 AND user_id = $3`, channelID, topicID, userID).Scan(&topicRead); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "topic read")
	}

	prev := max(memberRead, topicRead)
	maxID = min(maxID, c.TopMessageID)
	res := teled.ChannelRead{MaxID: max(prev, maxID)}

	if _, err := tx.Exec(ctx, `
INSERT INTO channel_topic_reads (channel_id, topic_id, user_id, read_inbox_max_id) VALUES ($1, $2, $3, $4)
ON CONFLICT (channel_id, topic_id, user_id) DO UPDATE SET read_inbox_max_id = excluded.read_inbox_max_id`,
		channelID, topicID, userID, res.MaxID); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "read")
	}

	rows, err := tx.Query(ctx, `
WITH read AS (
    SELECT m.from_user_id, max(m.channel_msg_id) AS max_id FROM messages m
    JOIN channel_members mb ON mb.channel_id = m.peer_channel_id AND mb.user_id = m.from_user_id
    WHERE m.peer_channel_id = $1 AND COALESCE(m.topic_id, 1) = $2 AND NOT m.deleted AND m.from_user_id <> $3
      AND m.channel_msg_id > $4 AND m.channel_msg_id <= $5
    GROUP BY m.from_user_id
)
INSERT INTO channel_topic_reads AS tr (channel_id, topic_id, user_id, read_outbox_max_id)
SELECT $1, $2, from_user_id, max_id FROM read
ON CONFLICT (channel_id, topic_id, user_id) DO UPDATE SET read_outbox_max_id = excluded.read_outbox_max_id
WHERE tr.read_outbox_max_id < excluded.read_outbox_max_id
RETURNING tr.user_id, tr.read_outbox_max_id`, channelID, topicID, userID, prev, maxID)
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

	if err := tx.QueryRow(ctx, `SELECT count(*) FROM messages WHERE peer_channel_id = $1 AND COALESCE(topic_id, 1) = $2
AND NOT deleted AND from_user_id <> $3 AND channel_msg_id > $4`, channelID, topicID, userID, res.MaxID).Scan(&res.UnreadCount); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "unread")
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ChannelRead{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}
