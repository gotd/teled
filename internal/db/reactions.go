package db

import (
	"context"
	"errors"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// SetReaction sets (or, with an empty emoji, removes) the caller's reaction.
func (db *DB) SetReaction(ctx context.Context, self, localID int64, emoji string) (teled.ReactionResult, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.ReactionResult{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var res teled.ReactionResult

	if err := tx.QueryRow(ctx, `
SELECT m.global_id, CASE WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END
FROM message_refs r JOIN messages m ON m.global_id = r.global_id
WHERE r.user_id = $1 AND r.message_id = $2 AND NOT m.deleted`,
		self, localID,
	).Scan(&res.GlobalID, &res.PeerUserID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.ReactionResult{}, teled.ErrMessageID
		}

		return teled.ReactionResult{}, gerrors.Wrap(err, "find message")
	}

	if emoji == "" {
		_, err = tx.Exec(ctx, `DELETE FROM message_reactions WHERE global_id = $1 AND user_id = $2`, res.GlobalID, self)
	} else {
		_, err = tx.Exec(ctx, `
INSERT INTO message_reactions (global_id, user_id, reaction) VALUES ($1, $2, $3)
ON CONFLICT (global_id, user_id) DO UPDATE SET reaction = excluded.reaction, date = now()`,
			res.GlobalID, self, emoji)
	}

	if err != nil {
		return teled.ReactionResult{}, gerrors.Wrap(err, "set reaction")
	}

	if res.PeerUserID != self {
		err := tx.QueryRow(ctx,
			`SELECT message_id FROM message_refs WHERE user_id = $1 AND global_id = $2`,
			res.PeerUserID, res.GlobalID,
		).Scan(&res.PeerLocalID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return teled.ReactionResult{}, gerrors.Wrap(err, "peer ref")
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.ReactionResult{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}
