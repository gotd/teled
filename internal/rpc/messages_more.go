package rpc

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/log"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const dialogsDefaultLimit = 100

// messagesGetDialogs returns the caller's dialog list with top messages.
func (h *Handler) messagesGetDialogs(ctx context.Context, req *tg.MessagesGetDialogsRequest) (tg.MessagesDialogsClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > dialogsDefaultLimit {
		limit = dialogsDefaultLimit
	}

	// Without folder_id the main list is meant, which is folder 0 too.
	dialogs, err := h.db.GetDialogs(ctx, caller.ID, req.FolderID, limit)
	if err != nil {
		return nil, h.internal(ctx, "get dialogs", err)
	}

	folders, err := h.db.DialogFolders(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "dialog folders", err)
	}

	drafts, err := h.db.Drafts(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "dialog drafts", err)
	}

	draftByPeer := make(map[int64]teled.Draft, len(drafts))
	for _, d := range drafts {
		draftByPeer[d.Peer] = d
	}

	e := newEntities()
	dated := make([]datedDialog, 0, len(dialogs))
	seen := make(map[int64]bool, len(dialogs))

	for _, dl := range dialogs {
		seen[dl.Peer] = true
		e.peer(dl.Peer)

		dd := datedDialog{key: dl.Peer, dialog: dialogOf(dl, draftByPeer)}

		top, err := h.db.GetHistory(ctx, caller.ID, dl.Peer, 0, 1)
		if err != nil {
			return nil, h.internal(ctx, "dialog top", err)
		}

		if len(top) > 0 {
			dd.top, dd.date = &top[0], top[0].Date
			e.message(top[0])
		}

		dated = append(dated, dd)
	}

	channels, err := h.channelDialogs(ctx, caller.ID, req.FolderID, folders, e)
	if err != nil {
		return nil, h.internal(ctx, "channel dialogs", err)
	}

	for _, dd := range channels {
		seen[dd.key] = true

		if dr, ok := draftByPeer[dd.key]; ok {
			dd.dialog.Draft = draftMessage(dr)
			dd.dialog.SetFlags()
		}
	}

	dated = append(dated, channels...)
	sortDialogs(dated)

	if len(dated) > limit {
		dated = dated[:limit]
	}

	outDialogs := make([]tg.DialogClass, 0, len(dated))
	messages := make([]tg.MessageClass, 0, len(dated))

	for _, dd := range dated {
		outDialogs = append(outDialogs, dd.dialog)

		if dd.top != nil {
			messages = append(messages, messageOf(*dd.top))
		}
	}

	// A draft alone forms a dialog (no messages exchanged yet). Prepend those
	// not already covered, newest draft first.
	draftOnly := make([]tg.DialogClass, 0)

	for _, dr := range drafts {
		if seen[dr.Peer] || folders[dr.Peer] != req.FolderID {
			continue
		}

		e.peer(dr.Peer)
		draftOnly = append(draftOnly, dialogOf(teled.Dialog{Peer: dr.Peer, FolderID: req.FolderID}, draftByPeer))
	}

	outDialogs = append(draftOnly, outDialogs...)

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "dialog entities", err)
	}

	return &tg.MessagesDialogs{Dialogs: outDialogs, Messages: messages, Users: users, Chats: chats}, nil
}

// dialogOf converts a dialog with its draft.
func dialogOf(dl teled.Dialog, drafts map[int64]teled.Draft) *tg.Dialog {
	d := &tg.Dialog{
		Peer:            tgPeer(dl.Peer),
		TopMessage:      int(dl.TopMessageID),
		ReadInboxMaxID:  int(dl.ReadInboxMaxID),
		ReadOutboxMaxID: int(dl.ReadOutboxMaxID),
		UnreadCount:     dl.UnreadCount,
		FolderID:        dl.FolderID,
	}

	if dr, ok := drafts[dl.Peer]; ok {
		d.Draft = draftMessage(dr)
	}

	d.SetFlags()

	return d
}

// messagesGetPeerDialogs returns dialog entries (read state, top message,
// draft) for specific peers. Clients call this to refresh the unread count
// after reading a chat (tdesktop's requestDialogEntry), so it must report the
// real read state — an empty reply leaves the unread badge stuck.
func (h *Handler) messagesGetPeerDialogs(ctx context.Context, peers []tg.InputDialogPeerClass) (*tg.MessagesPeerDialogs, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	dialogs, err := h.db.GetDialogs(ctx, caller.ID, teled.AllFolders, dialogsDefaultLimit)
	if err != nil {
		return nil, h.internal(ctx, "get dialogs", err)
	}

	folders, err := h.db.DialogFolders(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "dialog folders", err)
	}

	byPeer := make(map[int64]teled.Dialog, len(dialogs))
	for _, d := range dialogs {
		byPeer[d.Peer] = d
	}

	drafts, err := h.db.Drafts(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "dialog drafts", err)
	}

	draftByPeer := make(map[int64]teled.Draft, len(drafts))
	for _, d := range drafts {
		draftByPeer[d.Peer] = d
	}

	st, err := h.db.GetState(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "get state", err)
	}

	out := &tg.MessagesPeerDialogs{State: *tgState(st)}
	e := newEntities()

	var channels []datedDialog

	for _, p := range peers {
		dp, ok := p.(*tg.InputDialogPeer)
		if !ok {
			continue
		}

		peer, err := h.resolvePeer(ctx, caller, dp.Peer)
		if err != nil {
			continue
		}

		if peer.isChannel {
			if channels == nil {
				if channels, err = h.channelDialogs(ctx, caller.ID, teled.AllFolders, folders, e); err != nil {
					return nil, h.internal(ctx, "channel dialogs", err)
				}
			}

			for _, dd := range channels {
				if dd.key != peer.key {
					continue
				}

				if dr, ok := draftByPeer[dd.key]; ok {
					dd.dialog.Draft = draftMessage(dr)
					dd.dialog.SetFlags()
				}

				out.Dialogs = append(out.Dialogs, dd.dialog)
				if dd.top != nil {
					out.Messages = append(out.Messages, messageOf(*dd.top))
				}
			}

			continue
		}

		dl, ok := byPeer[peer.key]
		if !ok { // the conversation has no messages
			dl = teled.Dialog{Peer: peer.key}
		}

		dl.FolderID = folders[peer.key]
		out.Dialogs = append(out.Dialogs, dialogOf(dl, draftByPeer))

		e.peer(peer.key)

		top, err := h.db.GetHistory(ctx, caller.ID, peer.key, 0, 1)
		if err != nil {
			return nil, h.internal(ctx, "dialog top", err)
		}

		if len(top) > 0 {
			out.Messages = append(out.Messages, messageOf(top[0]))
			e.message(top[0])
		}
	}

	out.Users, out.Chats, err = h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "dialog entities", err)
	}

	return out, nil
}

// messagesReadHistory marks incoming messages of a conversation as read.
func (h *Handler) messagesReadHistory(ctx context.Context, req *tg.MessagesReadHistoryRequest) (*tg.MessagesAffectedMessages, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if peer.isChannel {
		// Channels are read with channels.readHistory.
		return nil, tgerr.New(400, "PEER_ID_INVALID")
	}

	res, err := h.db.ReadHistory(ctx, caller.ID, peer.key, int64(req.MaxID))
	if err != nil {
		return nil, h.internal(ctx, "read history", err)
	}

	now := int(time.Now().Unix())
	e := newEntities()
	e.peer(peer.key)

	// Sync the read to the caller's other sessions so the unread badge clears
	// everywhere.
	inbox := &tg.UpdateReadHistoryInbox{
		Peer: tgPeer(peer.key), MaxID: req.MaxID,
		StillUnreadCount: res.UnreadCount, Pts: res.InboxPts, PtsCount: 1,
	}
	inbox.SetFlags()
	h.pushWith(ctx, caller.ID, now, e, inbox)

	// Read-receipts: tell the senders their messages were read (their "sent"
	// ticks turn to "read"). A sender sees the private chat with the caller,
	// or the group.
	key := caller.ID
	if peer.isChat {
		key = peer.key
	}

	for _, rc := range res.Receipts {
		e := newEntities()
		e.peer(key)
		h.pushWith(ctx, rc.UserID, now, e, &tg.UpdateReadHistoryOutbox{
			Peer: tgPeer(key), MaxID: int(rc.MaxID), Pts: rc.Pts, PtsCount: 1,
		})
	}

	return &tg.MessagesAffectedMessages{Pts: res.InboxPts, PtsCount: 1}, nil
}

// pushWith best-effort pushes updates to userID with the entities of e.
func (h *Handler) pushWith(ctx context.Context, userID int64, date int, e *entities, updates ...tg.UpdateClass) {
	users, chats, err := h.resolve(ctx, userID, e)
	if err != nil {
		log.For(h.lg).Error(ctx, "push entities", log.Error(err))

		return
	}

	h.pushUpdates(ctx, userID, &tg.Updates{Updates: updates, Users: users, Chats: chats, Date: date})
}

// messagesEditMessage edits a message the caller sent.
func (h *Handler) messagesEditMessage(ctx context.Context, req *tg.MessagesEditMessageRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if media, ok := req.Media.(*tg.InputMediaPoll); ok {
		return h.closePoll(ctx, req, media)
	}

	entities, err := encodeEntities(req.Entities)
	if err != nil {
		return nil, tgerr.New(400, "ENTITY_BOUNDS_INVALID")
	}

	markup, err := botMarkup(caller, req.ReplyMarkup)
	if err != nil {
		return nil, err
	}

	edit := teled.MessageEdit{Entities: entities, ReplyMarkup: markup}
	if text, ok := req.GetMessage(); ok {
		edit.Text = &text
	}

	if peer.isChannel {
		return h.editChannelMessage(ctx, caller, peer, int64(req.ID), edit)
	}

	res, err := h.db.EditMessage(ctx, caller.ID, int64(req.ID), edit)
	if err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "edit message", err)
	}

	date := int(res.EditDate.Unix())

	for _, rc := range res.Recipients {
		m, ok, err := h.db.MessageByGlobal(ctx, rc.UserID, res.GlobalID)
		if err != nil || !ok {
			continue
		}

		u, err := h.updatesFor(ctx, rc.UserID, date, []teled.Message{m},
			&tg.UpdateEditMessage{Message: messageOf(m), Pts: rc.Pts, PtsCount: 1})
		if err != nil {
			log.For(h.lg).Error(ctx, "edit entities", log.Error(err))

			continue
		}

		h.pushUpdates(ctx, rc.UserID, u)
	}

	m, ok, err := h.db.MessageByGlobal(ctx, caller.ID, res.GlobalID)
	if err != nil || !ok {
		return nil, h.internal(ctx, "edited message", errors.Join(err, errors.New("no copy")))
	}

	u, err := h.updatesFor(ctx, caller.ID, date, []teled.Message{m},
		&tg.UpdateEditMessage{Message: messageOf(m), Pts: res.SelfPts, PtsCount: 1})
	if err != nil {
		return nil, h.internal(ctx, "edit entities", err)
	}

	return u, nil
}

// messagesDeleteMessages deletes messages by the caller's local ids.
func (h *Handler) messagesDeleteMessages(ctx context.Context, req *tg.MessagesDeleteMessagesRequest) (*tg.MessagesAffectedMessages, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	ids := make([]int64, len(req.ID))
	for i, id := range req.ID {
		ids[i] = int64(id)
	}

	res, err := h.db.DeleteMessages(ctx, caller.ID, ids)
	if err != nil {
		return nil, h.internal(ctx, "delete messages", err)
	}

	// The message is gone for both: the other side learns which of its ids.
	// Without revoke Telegram would keep the other copy; teled stores one
	// canonical message, so it always deletes for both.
	for _, p := range res.Peers {
		h.push(ctx, p.UserID, nil, int(time.Now().Unix()), &tg.UpdateDeleteMessages{
			Messages: int64sToInts(p.LocalIDs),
			Pts:      p.Pts,
			PtsCount: p.PtsCount,
		})
	}

	return &tg.MessagesAffectedMessages{Pts: res.Pts, PtsCount: res.PtsCount}, nil
}

func int64sToInts(ids []int64) []int {
	out := make([]int, len(ids))
	for i, id := range ids {
		out[i] = int(id)
	}

	return out
}
