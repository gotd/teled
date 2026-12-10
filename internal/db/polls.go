package db

import (
	"context"
	"encoding/json"
	"time"

	"github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// pollRow is messageSelect's poll column: the stored definition with the
// closed flag and the votes.
type pollRow struct {
	teled.Poll

	Closed bool          `json:"closed"`
	Votes  []pollVoteRow `json:"votes"`
}

type pollVoteRow struct {
	UserID int64 `json:"user_id"`
	Option int   `json:"option"`
	Date   int64 `json:"date"`
	My     bool  `json:"my"`
}

func (r *pollRow) poll() *teled.Poll {
	p := r.Poll
	p.Closed = r.Closed

	for _, v := range r.Votes {
		p.Votes = append(p.Votes, teled.PollVote{UserID: v.UserID, Option: v.Option, Date: time.Unix(v.Date, 0), My: v.My})
	}

	return &p
}

// insertPoll stores the poll of a new message, if any.
func insertPoll(ctx context.Context, tx pgx.Tx, globalID int64, p *teled.Poll) error {
	if p == nil {
		return nil
	}

	data, err := json.Marshal(p)
	if err != nil {
		return errors.Wrap(err, "encode poll")
	}

	if _, err := tx.Exec(ctx, `INSERT INTO polls (global_id, poll) VALUES ($1, $2)`, globalID, data); err != nil {
		return errors.Wrap(err, "insert poll")
	}

	return nil
}

// Vote replaces userID's votes in a poll.
func (db *DB) Vote(ctx context.Context, globalID, userID int64, options []int) ([]int64, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var closed bool
	if err := tx.QueryRow(ctx, `SELECT closed FROM polls WHERE global_id = $1 FOR UPDATE`, globalID).Scan(&closed); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, teled.ErrMessageID
		}

		return nil, errors.Wrap(err, "find poll")
	}

	if closed {
		return nil, teled.ErrPollClosed
	}

	if _, err := tx.Exec(ctx, `DELETE FROM poll_votes WHERE global_id = $1 AND user_id = $2`, globalID, userID); err != nil {
		return nil, errors.Wrap(err, "retract")
	}

	for _, o := range options {
		if _, err := tx.Exec(ctx, `INSERT INTO poll_votes (global_id, user_id, option) VALUES ($1, $2, $3)`,
			globalID, userID, o); err != nil {
			return nil, errors.Wrap(err, "vote")
		}
	}

	others, err := holders(ctx, tx, globalID, userID)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, errors.Wrap(err, "commit")
	}

	return others, nil
}

// ClosePoll closes a poll.
func (db *DB) ClosePoll(ctx context.Context, globalID, userID int64) ([]int64, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	tag, err := tx.Exec(ctx, `UPDATE polls SET closed = TRUE WHERE global_id = $1`, globalID)
	if err != nil {
		return nil, errors.Wrap(err, "close poll")
	}

	if tag.RowsAffected() == 0 {
		return nil, teled.ErrMessageID
	}

	others, err := holders(ctx, tx, globalID, userID)
	if err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, errors.Wrap(err, "commit")
	}

	return others, nil
}

// holders returns the users other than self with a copy of a message.
func holders(ctx context.Context, tx pgx.Tx, globalID, self int64) ([]int64, error) {
	rows, err := tx.Query(ctx,
		`SELECT user_id FROM message_refs WHERE global_id = $1 AND user_id <> $2 ORDER BY user_id`, globalID, self)
	if err != nil {
		return nil, errors.Wrap(err, "holders")
	}

	out, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, errors.Wrap(err, "holders")
	}

	return out, nil
}
