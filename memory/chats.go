package memory

import (
	"context"
	"slices"
	"time"

	"github.com/gotd/teled"
)

// chatCopy returns a copy of c that does not share its members.
func chatCopy(c *teled.Chat) teled.Chat {
	out := *c
	out.Members = slices.Clone(c.Members)

	return out
}

// CreateChat creates a basic group of the creator and members.
func (d *DB) CreateChat(_ context.Context, creatorID int64, title string, memberIDs []int64) (teled.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := time.Now()
	d.chatSeq++
	c := &teled.Chat{ID: d.chatSeq, Title: title, CreatorID: creatorID, Date: now, Version: 1}
	c.Members = append(c.Members, teled.ChatMember{UserID: creatorID, InviterID: creatorID, Date: now})

	for _, id := range memberIDs {
		if id != creatorID && !c.Member(id) {
			c.Members = append(c.Members, teled.ChatMember{UserID: id, InviterID: creatorID, Date: now})
		}
	}

	d.chats[c.ID] = c

	return chatCopy(c), nil
}

// ChatByID returns a basic group with its members.
func (d *DB) ChatByID(_ context.Context, id int64) (teled.Chat, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	c, ok := d.chats[id]
	if !ok {
		return teled.Chat{}, false, nil
	}

	return chatCopy(c), true, nil
}

// ChatsByIDs returns the basic groups that exist among ids.
func (d *DB) ChatsByIDs(_ context.Context, ids []int64) ([]teled.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var out []teled.Chat

	for _, id := range ids {
		if c, ok := d.chats[id]; ok {
			out = append(out, chatCopy(c))
		}
	}

	return out, nil
}

// AddChatMember adds userID to a basic group.
func (d *DB) AddChatMember(_ context.Context, chatID, userID, inviterID int64) (teled.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	c, ok := d.chats[chatID]
	if !ok {
		return teled.Chat{}, teled.ErrChatID
	}

	if c.Member(userID) {
		return teled.Chat{}, teled.ErrChatMember
	}

	c.Members = append(c.Members, teled.ChatMember{UserID: userID, InviterID: inviterID, Date: time.Now()})
	c.Version++

	return chatCopy(c), nil
}

// RemoveChatMember removes userID from a basic group.
func (d *DB) RemoveChatMember(_ context.Context, chatID, userID int64) (teled.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	c, ok := d.chats[chatID]
	if !ok || !c.Member(userID) {
		return teled.Chat{}, teled.ErrChatID
	}

	c.Members = slices.DeleteFunc(c.Members, func(m teled.ChatMember) bool { return m.UserID == userID })
	c.Version++

	return chatCopy(c), nil
}

// EditChatTitle renames a basic group.
func (d *DB) EditChatTitle(_ context.Context, chatID int64, title string) (teled.Chat, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	c, ok := d.chats[chatID]
	if !ok {
		return teled.Chat{}, teled.ErrChatID
	}

	c.Title = title

	return chatCopy(c), nil
}
