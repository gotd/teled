package rpc

import (
	"context"
	"strings"
	"time"

	"github.com/gotd/td/tg"

	"github.com/gotd/teled"
)

// draftMessage converts a stored draft to its wire form, auto-detecting link
// and mention entities like a sent message.
func draftMessage(d teled.Draft) *tg.DraftMessage {
	m := &tg.DraftMessage{Message: d.Text, Date: int(d.Date.Unix())}
	if ents := messageEntities(d.Text); len(ents) > 0 {
		m.Entities = ents
	}

	m.SetFlags()

	return m
}

// draftUpdate builds an UpdateDraftMessage for a peer.
func draftUpdate(peerID int64, draft tg.DraftMessageClass) *tg.UpdateDraftMessage {
	upd := &tg.UpdateDraftMessage{Peer: tgPeer(peerID), Draft: draft}
	upd.SetFlags()

	return upd
}

// messagesSaveDraft stores (or clears) the caller's draft for a peer and syncs
// it to the caller's other sessions via updateDraftMessage.
func (h *Handler) messagesSaveDraft(ctx context.Context, req *tg.MessagesSaveDraftRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return false, err
	}

	date, err := h.db.SaveDraft(ctx, caller.ID, peer.key, req.Message)
	if err != nil {
		return false, h.internal(ctx, "save draft", err)
	}

	var draft tg.DraftMessageClass = &tg.DraftMessageEmpty{}
	if strings.TrimSpace(req.Message) != "" {
		draft = draftMessage(teled.Draft{Peer: peer.key, Text: req.Message, Date: date})
	}

	e := newEntities()
	e.peer(peer.key)
	h.pushWith(ctx, caller.ID, int(time.Now().Unix()), e, draftUpdate(peer.key, draft))

	return true, nil
}

// messagesGetAllDrafts returns all of the caller's saved drafts as a batch of
// updateDraftMessage updates.
func (h *Handler) messagesGetAllDrafts(ctx context.Context) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	drafts, err := h.db.Drafts(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "get drafts", err)
	}

	updates := make([]tg.UpdateClass, 0, len(drafts))
	e := newEntities()

	for _, d := range drafts {
		updates = append(updates, draftUpdate(d.Peer, draftMessage(d)))
		e.peer(d.Peer)
	}

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "draft entities", err)
	}

	return &tg.Updates{Updates: updates, Users: users, Chats: chats, Date: int(time.Now().Unix())}, nil
}
