package db

import (
	"context"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// SetLinkedChat links a broadcast channel with its discussion group.
func (db *DB) SetLinkedChat(ctx context.Context, channelID, groupID int64) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	for _, id := range []int64{channelID, groupID} {
		if id == 0 {
			continue
		}

		if _, err := channel(ctx, tx, id); err != nil {
			return err
		}
	}

	// Undo the previous links of both sides.
	if _, err := tx.Exec(ctx, `
UPDATE channels SET linked_chat_id = NULL WHERE id = ANY($1) OR linked_chat_id = ANY($1)`,
		[]int64{channelID, groupID}); err != nil {
		return gerrors.Wrap(err, "unlink")
	}

	if groupID != 0 {
		if _, err := tx.Exec(ctx, `
UPDATE channels SET linked_chat_id = CASE id WHEN $1 THEN $2 ELSE $1 END WHERE id IN ($1, $2)`,
			channelID, groupID); err != nil {
			return gerrors.Wrap(err, "link")
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return gerrors.Wrap(err, "commit")
	}

	return nil
}

// Discussions returns the comment threads of posts of a broadcast channel.
func (db *DB) Discussions(ctx context.Context, self, channelID int64, postIDs []int64) ([]teled.Discussion, error) {
	c, err := channel(ctx, db.pool, channelID)
	if err != nil {
		return nil, err
	}

	if c.LinkedChatID == 0 {
		return nil, nil
	}

	rows, err := db.pool.Query(ctx, `
SELECT r.fwd_channel_post, r.channel_msg_id, s.n, s.max_id,
       LEAST(s.max_id, GREATEST(COALESCE(mb.read_inbox_max_id, 0), COALESCE(tr.read_inbox_max_id, 0)))
FROM messages r
LEFT JOIN channel_members mb ON mb.channel_id = r.peer_channel_id AND mb.user_id = $1
LEFT JOIN channel_topic_reads tr ON tr.channel_id = r.peer_channel_id AND tr.topic_id = r.channel_msg_id AND tr.user_id = $1
CROSS JOIN LATERAL (SELECT count(*) AS n, COALESCE(max(x.channel_msg_id), 0) AS max_id FROM messages x
                    WHERE x.peer_channel_id = r.peer_channel_id AND x.topic_id = r.channel_msg_id AND NOT x.deleted) s
WHERE r.peer_channel_id = $2 AND r.fwd_from_channel_id = $3 AND r.fwd_channel_post = ANY($4) AND NOT r.deleted
ORDER BY r.fwd_channel_post`, self, c.LinkedChatID, channelID, postIDs)
	if err != nil {
		return nil, gerrors.Wrap(err, "discussions")
	}

	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.Discussion, error) {
		d := teled.Discussion{GroupID: c.LinkedChatID}

		err := row.Scan(&d.PostID, &d.RootID, &d.Count, &d.MaxID, &d.ReadMaxID)

		return d, err
	})
	if err != nil {
		return nil, gerrors.Wrap(err, "discussions")
	}

	return out, nil
}
