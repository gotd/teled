package rpc

import (
	"context"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

// messagesSetTyping relays the caller's typing action to the peer's live
// sessions. It is transient and best-effort: nothing is persisted, and the
// action is dropped if the peer has no connected session.
func (h *Handler) messagesSetTyping(ctx context.Context, req *tg.MessagesSetTypingRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return false, err
	}

	if peer.isChannel {
		if err := h.typingChannel(ctx, caller, peer, req.Action); err != nil {
			return false, err
		}

		return true, nil
	}

	now := int(time.Now().Unix())

	if peer.isChat {
		if !peer.chat.Member(caller.ID) {
			return false, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
		}

		for _, m := range peer.chat.Members {
			if m.UserID == caller.ID {
				continue
			}

			e := newEntities()
			e.user(caller.ID)
			e.peer(peer.key)
			h.pushWith(ctx, m.UserID, now, e, &tg.UpdateChatUserTyping{
				ChatID: peer.chat.ID, FromID: &tg.PeerUser{UserID: caller.ID}, Action: req.Action,
			})
		}

		return true, nil
	}

	// Typing in Saved Messages has no other party to notify.
	if peer.user.ID != caller.ID {
		h.push(ctx, peer.user.ID,
			[]tg.UserClass{h.tgUser(caller, false), h.tgUser(peer.user, true)},
			now,
			&tg.UpdateUserTyping{UserID: caller.ID, Action: req.Action},
		)
	}

	return true, nil
}
