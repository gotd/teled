package rpc

import (
	"context"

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

	from, err := h.resolvePeerUser(ctx, caller, req.FromPeer)
	if err != nil {
		return nil, err
	}

	to, err := h.resolvePeerUser(ctx, caller, req.ToPeer)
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

		if !ok || m.PeerUserID != from.ID {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		msgs[i] = m
	}

	res := &tg.Updates{}
	authors := map[int64]struct{}{}

	for i, m := range msgs {
		out := teled.Outgoing{
			FromID:   caller.ID,
			PeerID:   to.ID,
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

			authors[out.FwdFromUserID] = struct{}{}
		}

		sent, err := h.db.SendMessage(ctx, out)
		if err != nil {
			return nil, h.internal(ctx, "forward message", err)
		}

		view, err := h.view(ctx, caller.ID, sent.GlobalID)
		if err != nil {
			return nil, h.internal(ctx, "forwarded message", err)
		}

		var others []int64
		if !req.DropAuthor {
			others = []int64{out.FwdFromUserID}
		}

		h.deliver(ctx, caller, to, sent, others...)

		res.Updates = append(res.Updates,
			&tg.UpdateMessageID{ID: int(sent.SenderLocalID), RandomID: req.RandomID[i]},
			&tg.UpdateNewMessage{Message: view, Pts: sent.SenderPts, PtsCount: 1},
		)
		res.Date = int(sent.Date.Unix())
	}

	authors[caller.ID] = struct{}{}
	authors[to.ID] = struct{}{}

	ids := make([]int64, 0, len(authors))
	for id := range authors {
		ids = append(ids, id)
	}

	users, err := h.db.UsersByIDs(ctx, ids)
	if err != nil {
		return nil, h.internal(ctx, "forward users", err)
	}

	for _, u := range users {
		res.Users = append(res.Users, h.tgUser(u, u.ID == caller.ID))
	}

	return res, nil
}
