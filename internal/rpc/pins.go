package rpc

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// messagesUpdatePinnedMessage pins or unpins a message in a DM. Without
// pm_oneside the pin applies to both participants, each under their own
// message id. The "pinned a message" service message is not sent.
func (h *Handler) messagesUpdatePinnedMessage(ctx context.Context, req *tg.MessagesUpdatePinnedMessageRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if peer.isChannel {
		return h.pinChannelMessage(ctx, caller, peer, int64(req.ID), !req.Unpin)
	}

	m, ok, err := h.db.MessageByLocal(ctx, caller.ID, int64(req.ID))
	if err != nil {
		return nil, h.internal(ctx, "pinned message", err)
	}

	if !ok || m.Peer != peer.key {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	pinned := !req.Unpin

	res, err := h.db.PinMessage(ctx, caller.ID, int64(req.ID), pinned, req.PmOneside)
	if err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "pin message", err)
	}

	now := int(time.Now().Unix())

	// The others see the private chat with the caller, or the group.
	key := caller.ID
	if peer.isChat {
		key = peer.key
	}

	for _, p := range res.Peers {
		e := newEntities()
		e.peer(key)
		h.pushWith(ctx, p.UserID, now, e, pinnedUpdate(key, []int64{p.LocalID}, pinned, p.Pts, 1))
	}

	e := newEntities()
	e.peer(peer.key)

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "pin entities", err)
	}

	return &tg.Updates{
		Updates: []tg.UpdateClass{pinnedUpdate(peer.key, []int64{int64(req.ID)}, pinned, res.Pts, 1)},
		Users:   users,
		Chats:   chats,
		Date:    now,
	}, nil
}

// pinnedUpdate builds the updatePinnedMessages of a DM with peer.
func pinnedUpdate(peer int64, ids []int64, pinned bool, pts, ptsCount int) *tg.UpdatePinnedMessages {
	u := &tg.UpdatePinnedMessages{
		Pinned:   pinned,
		Peer:     tgPeer(peer),
		Messages: int64sToInts(ids),
		Pts:      pts,
		PtsCount: ptsCount,
	}
	u.SetFlags()

	return u
}

// searchPinned returns the caller's pinned messages with peer, newest first,
// keeping those whose text matches q when it is not empty.
func (h *Handler) searchPinned(ctx context.Context, self, peer int64, q string, limit int) ([]teled.Message, error) {
	msgs, err := h.db.PinnedMessages(ctx, self, peer, 0)
	if err != nil {
		return nil, err
	}

	if q = strings.ToLower(strings.TrimSpace(q)); q != "" {
		var matched []teled.Message

		for _, m := range msgs {
			if strings.Contains(strings.ToLower(m.Text), q) {
				matched = append(matched, m)
			}
		}

		msgs = matched
	}

	if len(msgs) > limit {
		msgs = msgs[:limit]
	}

	return msgs, nil
}
