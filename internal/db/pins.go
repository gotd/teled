package db

import (
	"context"
	"errors"
	"strconv"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// PinMessage pins (or unpins) the caller's message and, unless oneSide, the
// other participant's copy, logging a pin update for each.
func (db *DB) PinMessage(ctx context.Context, self, localID int64, pinned, oneSide bool) (teled.PinResult, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.PinResult{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var (
		res  teled.PinResult
		peer int64
	)

	if err := tx.QueryRow(ctx, `
UPDATE message_refs r SET pinned = $3
FROM messages m
WHERE m.global_id = r.global_id AND r.user_id = $1 AND r.message_id = $2 AND NOT m.deleted
RETURNING r.global_id, CASE WHEN m.peer_chat_id IS NOT NULL THEN -m.peer_chat_id
    WHEN m.from_user_id = $1 THEN m.peer_user_id ELSE m.from_user_id END`,
		self, localID, pinned,
	).Scan(&res.GlobalID, &peer); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.PinResult{}, teled.ErrMessageID
		}

		return teled.PinResult{}, gerrors.Wrap(err, "pin")
	}

	if res.Pts, err = allocatePts(ctx, tx, self, 1); err != nil {
		return teled.PinResult{}, gerrors.Wrap(err, "allocate self")
	}

	if err := logUpdate(ctx, tx, self, res.Pts, 1, updPin, nil, teled.EncodePinned(peer, []int64{localID}, pinned)); err != nil {
		return teled.PinResult{}, gerrors.Wrap(err, "log self")
	}

	if !oneSide && peer != self {
		others, err := copies(ctx, tx, self, res.GlobalID)
		if err != nil {
			return teled.PinResult{}, err
		}

		// The others see the private chat with the caller, or the group.
		key := self
		if peer < 0 {
			key = peer
		}

		for _, rc := range others {
			if _, err := tx.Exec(ctx,
				`UPDATE message_refs SET pinned = $3 WHERE user_id = $1 AND global_id = $2`,
				rc.UserID, res.GlobalID, pinned,
			); err != nil {
				return teled.PinResult{}, gerrors.Wrap(err, "pin peer")
			}

			p := teled.PeerPinned{UserID: rc.UserID, LocalID: rc.LocalID}
			if p.Pts, err = allocatePts(ctx, tx, rc.UserID, 1); err != nil {
				return teled.PinResult{}, gerrors.Wrap(err, "allocate peer")
			}

			if err := logUpdate(ctx, tx, rc.UserID, p.Pts, 1, updPin, nil, teled.EncodePinned(key, []int64{p.LocalID}, pinned)); err != nil {
				return teled.PinResult{}, gerrors.Wrap(err, "log peer")
			}

			res.Peers = append(res.Peers, p)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.PinResult{}, gerrors.Wrap(err, "commit")
	}

	return res, nil
}

// PinnedMessages returns the caller's pinned messages with peer, newest first.
func (db *DB) PinnedMessages(ctx context.Context, self, peer int64, limit int) ([]teled.Message, error) {
	q := historySelect + " AND r.pinned ORDER BY r.message_id DESC"
	if limit > 0 {
		q += " LIMIT " + strconv.Itoa(limit)
	}

	rows, err := db.pool.Query(ctx, q, self, peer)
	if err != nil {
		return nil, gerrors.Wrap(err, "query")
	}
	defer rows.Close()

	var msgs []teled.Message

	for rows.Next() {
		m, err := scanMessage(rows)
		if err != nil {
			return nil, gerrors.Wrap(err, "scan")
		}

		msgs = append(msgs, m)
	}

	if err := rows.Err(); err != nil {
		return nil, gerrors.Wrap(err, "rows")
	}

	return msgs, nil
}
