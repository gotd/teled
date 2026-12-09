package db

import (
	"context"
	"errors"

	gerrors "github.com/go-faster/errors"
	"github.com/jackc/pgx/v5"

	"github.com/gotd/teled"
)

// CreateChat creates a basic group of the creator and members.
func (db *DB) CreateChat(ctx context.Context, creatorID int64, title string, memberIDs []int64) (teled.Chat, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var id int64
	if err := tx.QueryRow(ctx,
		`INSERT INTO chats (title, creator_id) VALUES ($1, $2) RETURNING id`, title, creatorID,
	).Scan(&id); err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "insert chat")
	}

	for _, userID := range append([]int64{creatorID}, memberIDs...) {
		if _, err := tx.Exec(ctx,
			`INSERT INTO chat_members (chat_id, user_id, inviter_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			id, userID, creatorID,
		); err != nil {
			return teled.Chat{}, gerrors.Wrap(err, "insert member")
		}
	}

	c, err := chatTx(ctx, tx, id)
	if err != nil {
		return teled.Chat{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "commit")
	}

	return c, nil
}

// querier is a pool or a transaction.
type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// chatTx reads a chat with its members; ErrChatID when it does not exist.
func chatTx(ctx context.Context, q querier, id int64) (teled.Chat, error) {
	c := teled.Chat{ID: id}
	if err := q.QueryRow(ctx,
		`SELECT title, creator_id, date, version FROM chats WHERE id = $1`, id,
	).Scan(&c.Title, &c.CreatorID, &c.Date, &c.Version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.Chat{}, teled.ErrChatID
		}

		return teled.Chat{}, gerrors.Wrap(err, "chat")
	}

	rows, err := q.Query(ctx,
		`SELECT user_id, inviter_id, date FROM chat_members WHERE chat_id = $1 ORDER BY date, user_id`, id)
	if err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "members")
	}

	c.Members, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (teled.ChatMember, error) {
		var m teled.ChatMember

		err := row.Scan(&m.UserID, &m.InviterID, &m.Date)

		return m, err
	})
	if err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "members")
	}

	return c, nil
}

// ChatByID returns a basic group with its members.
func (db *DB) ChatByID(ctx context.Context, id int64) (teled.Chat, bool, error) {
	c, err := chatTx(ctx, db.pool, id)
	if errors.Is(err, teled.ErrChatID) {
		return teled.Chat{}, false, nil
	}

	if err != nil {
		return teled.Chat{}, false, err
	}

	return c, true, nil
}

// ChatsByIDs returns the basic groups that exist among ids.
func (db *DB) ChatsByIDs(ctx context.Context, ids []int64) ([]teled.Chat, error) {
	var out []teled.Chat

	for _, id := range ids {
		c, ok, err := db.ChatByID(ctx, id)
		if err != nil {
			return nil, err
		}

		if ok {
			out = append(out, c)
		}
	}

	return out, nil
}

// AddChatMember adds userID to a basic group.
func (db *DB) AddChatMember(ctx context.Context, chatID, userID, inviterID int64) (teled.Chat, error) {
	return db.changeChat(ctx, chatID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`INSERT INTO chat_members (chat_id, user_id, inviter_id) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`,
			chatID, userID, inviterID)
		if err != nil {
			return gerrors.Wrap(err, "insert member")
		}

		if tag.RowsAffected() == 0 {
			return teled.ErrChatMember
		}

		return bumpVersion(ctx, tx, chatID)
	})
}

// RemoveChatMember removes userID from a basic group.
func (db *DB) RemoveChatMember(ctx context.Context, chatID, userID int64) (teled.Chat, error) {
	return db.changeChat(ctx, chatID, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM chat_members WHERE chat_id = $1 AND user_id = $2`, chatID, userID)
		if err != nil {
			return gerrors.Wrap(err, "delete member")
		}

		if tag.RowsAffected() == 0 {
			return teled.ErrChatID
		}

		return bumpVersion(ctx, tx, chatID)
	})
}

// EditChatTitle renames a basic group.
func (db *DB) EditChatTitle(ctx context.Context, chatID int64, title string) (teled.Chat, error) {
	return db.changeChat(ctx, chatID, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE chats SET title = $2 WHERE id = $1`, chatID, title); err != nil {
			return gerrors.Wrap(err, "update title")
		}

		return nil
	})
}

func bumpVersion(ctx context.Context, tx pgx.Tx, chatID int64) error {
	if _, err := tx.Exec(ctx, `UPDATE chats SET version = version + 1 WHERE id = $1`, chatID); err != nil {
		return gerrors.Wrap(err, "bump version")
	}

	return nil
}

// changeChat applies f to an existing chat in a transaction and returns the
// chat after it.
func (db *DB) changeChat(ctx context.Context, chatID int64, f func(tx pgx.Tx) error) (teled.Chat, error) {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "begin")
	}

	defer func() { _ = tx.Rollback(ctx) }()

	var exists bool
	if err := tx.QueryRow(ctx, `SELECT true FROM chats WHERE id = $1 FOR UPDATE`, chatID).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return teled.Chat{}, teled.ErrChatID
		}

		return teled.Chat{}, gerrors.Wrap(err, "lock chat")
	}

	if err := f(tx); err != nil {
		return teled.Chat{}, err
	}

	c, err := chatTx(ctx, tx, chatID)
	if err != nil {
		return teled.Chat{}, err
	}

	if err := tx.Commit(ctx); err != nil {
		return teled.Chat{}, gerrors.Wrap(err, "commit")
	}

	return c, nil
}
