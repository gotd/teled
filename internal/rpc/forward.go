package rpc

import (
	"context"
	"errors"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// messagesForwardMessages copies the caller's messages from one conversation
// into another. Each copy carries a forward header naming the original
// author, kept through re-forwards, unless drop_author asks for none.
func (h *Handler) messagesForwardMessages(ctx context.Context, req *tg.MessagesForwardMessagesRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	from, err := h.resolvePeer(ctx, caller, req.FromPeer)
	if err != nil {
		return nil, err
	}

	to, err := h.resolvePeer(ctx, caller, req.ToPeer)
	if err != nil {
		return nil, err
	}

	if len(req.ID) == 0 || len(req.RandomID) != len(req.ID) {
		return nil, tgerr.New(400, "RANDOM_ID_INVALID")
	}

	// Check every id first, so a bad one forwards nothing.
	msgs := make([]teled.Message, len(req.ID))

	for i, id := range req.ID {
		m, ok, err := h.db.MessageByLocal(ctx, caller.ID, int64(id))
		if err != nil {
			return nil, h.internal(ctx, "forwarded message", err)
		}

		if !ok || m.Peer != from.key || m.Action != nil {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		msgs[i] = m
	}

	var (
		updates []tg.UpdateClass
		sentMsg []teled.Message
		date    int
	)

	for i, m := range msgs {
		out := teled.Outgoing{
			FromID:   caller.ID,
			PeerID:   to.key,
			Text:     m.Text,
			Entities: m.Entities,
			RandomID: req.RandomID[i],
		}

		if m.Media != nil {
			out.MediaFileID = m.Media.ID
		}

		if !req.DropAuthor {
			out.FwdFromUserID, out.FwdDate = m.FromUserID, m.Date
			if m.FwdFromUserID != 0 {
				out.FwdFromUserID, out.FwdDate = m.FwdFromUserID, m.FwdDate
			}
		}

		sent, err := h.db.SendMessage(ctx, out)
		if err != nil {
			if errors.Is(err, teled.ErrChatID) {
				return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
			}

			return nil, h.internal(ctx, "forward message", err)
		}

		view, ok, err := h.db.MessageByGlobal(ctx, caller.ID, sent.GlobalID)
		if err != nil || !ok {
			return nil, h.internal(ctx, "forwarded message", errors.Join(err, errors.New("no copy")))
		}

		h.deliver(ctx, sent)

		updates = append(updates,
			&tg.UpdateMessageID{ID: int(sent.SenderLocalID), RandomID: req.RandomID[i]},
			&tg.UpdateNewMessage{Message: messageOf(view), Pts: sent.SenderPts, PtsCount: 1},
		)
		sentMsg = append(sentMsg, view)
		date = int(sent.Date.Unix())
	}

	res, err := h.updatesFor(ctx, caller.ID, date, sentMsg, updates...)
	if err != nil {
		return nil, h.internal(ctx, "forward entities", err)
	}

	return res, nil
}
