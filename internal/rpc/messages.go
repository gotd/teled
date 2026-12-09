package rpc

import (
	"github.com/go-faster/errors"

	"context"
	"slices"
	"sort"

	"github.com/gotd/log"
	"github.com/gotd/td/proto"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const (
	historyDefaultLimit = 100
	historyMaxLimit     = 100
)

// messagesSendMessage persists a DM and returns the sender's updates
// (UpdateMessageID mapping random_id -> id, then UpdateNewMessage).
func (h *Handler) messagesSendMessage(ctx context.Context, req *tg.MessagesSendMessageRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeerUser(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	entities, err := encodeEntities(req.Entities)
	if err != nil {
		return nil, tgerr.New(400, "ENTITY_BOUNDS_INVALID")
	}

	markup, err := botMarkup(caller, req.ReplyMarkup)
	if err != nil {
		return nil, err
	}

	sent, err := h.db.SendMessage(ctx, teled.Outgoing{
		FromID:         caller.ID,
		PeerID:         peer.ID,
		Text:           req.Message,
		Entities:       entities,
		RandomID:       req.RandomID,
		ReplyToLocalID: replyToID(req.ReplyTo),
		ReplyMarkup:    markup,
	})
	if err != nil {
		return nil, h.internal(ctx, "send message", err)
	}

	out, err := h.view(ctx, caller.ID, sent.GlobalID)
	if err != nil {
		return nil, h.internal(ctx, "sent message", err)
	}

	h.deliver(ctx, caller, peer, sent)

	// BotFather answers DMs to it inline: its replies are persisted and pushed
	// before this RPC returns, so they are immediately visible in history.
	if peer.ID == teled.BotFatherID {
		h.handleBotFather(ctx, caller, peer, req.Message)
	}

	return &tg.Updates{
		Updates: []tg.UpdateClass{
			&tg.UpdateMessageID{ID: int(sent.SenderLocalID), RandomID: req.RandomID},
			&tg.UpdateNewMessage{Message: out, Pts: sent.SenderPts, PtsCount: 1},
		},
		Users: []tg.UserClass{h.tgUser(caller, true), h.tgUser(peer, false)},
		Date:  int(sent.Date.Unix()),
	}, nil
}

// replyToID returns the id of the message replied to, 0 when not a reply.
func replyToID(r tg.InputReplyToClass) int64 {
	if r, ok := r.(*tg.InputReplyToMessage); ok {
		return int64(r.ReplyToMsgID)
	}

	return 0
}

// view returns userID's copy of a stored message.
func (h *Handler) view(ctx context.Context, userID, globalID int64) (*tg.Message, error) {
	m, ok, err := h.db.MessageByGlobal(ctx, userID, globalID)
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, errors.Errorf("message %d has no copy for user %d", globalID, userID)
	}

	return dmMessage(m), nil
}

// push best-effort delivers updates to a user's live sessions.
func (h *Handler) push(ctx context.Context, userID int64, users []tg.UserClass, date int, updates ...tg.UpdateClass) {
	server := serverFrom(ctx)
	sessions := h.sessions.get(userID)

	if server == nil || len(sessions) == 0 {
		return
	}

	wrap := &tg.Updates{Updates: updates, Users: users, Date: date}
	for _, s := range sessions {
		if err := server.Send(ctx, s, proto.MessageFromServer, wrap); err != nil {
			// The connection is gone (client disconnected); drop the stale session
			// so we stop pushing to it. It re-registers on the next request.
			log.For(h.lg).Debug(ctx, "push failed; dropping dead session", log.Error(err))
			h.sessions.untrack(userID, s.ID)
		}
	}
}

// deliver best-effort pushes the new message to the recipient's live sessions.
// others are further users the message mentions (the author of a forward).
func (h *Handler) deliver(ctx context.Context, from, peer teled.User, sent teled.SentMessage, others ...int64) {
	if sent.SelfChat {
		return
	}

	incoming, err := h.view(ctx, peer.ID, sent.GlobalID)
	if err != nil {
		log.For(h.lg).Error(ctx, "deliver", log.Error(err))
		return
	}

	users := []tg.UserClass{h.tgUser(from, false), h.tgUser(peer, true)}

	if len(others) > 0 {
		more, err := h.db.UsersByIDs(ctx, others)
		if err != nil {
			log.For(h.lg).Error(ctx, "deliver users", log.Error(err))
		}

		for _, u := range more {
			users = append(users, h.tgUser(u, u.ID == peer.ID))
		}
	}

	updates := []tg.UpdateClass{&tg.UpdateNewMessage{Message: incoming, Pts: sent.RecipientPts, PtsCount: 1}}

	// The message took the chat out of the recipient's archive.
	if sent.RecipientFolderPts != 0 {
		updates = append(updates, folderUpdate(
			[]teled.FolderPeer{{PeerUserID: from.ID, FolderID: teled.FolderMain}}, sent.RecipientFolderPts, 1,
		))
	}

	h.push(ctx, peer.ID, users, int(sent.Date.Unix()), updates...)
}

// messagesGetHistory returns the conversation with a peer, newest first.
func (h *Handler) messagesGetHistory(ctx context.Context, req *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeerUser(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	msgs, err := h.history(ctx, caller.ID, peer.ID, req.OffsetID, req.AddOffset, limit)
	if err != nil {
		return nil, h.internal(ctx, "get history", err)
	}

	msgs = slices.DeleteFunc(msgs, func(m teled.Message) bool {
		return (req.MinID > 0 && m.LocalID <= int64(req.MinID)) || (req.MaxID > 0 && m.LocalID >= int64(req.MaxID))
	})

	out := make([]tg.MessageClass, 0, len(msgs))
	for i := range msgs {
		out = append(out, dmMessage(msgs[i]))
	}

	return &tg.MessagesMessages{
		Messages: out,
		Users:    []tg.UserClass{h.tgUser(caller, true), h.tgUser(peer, false)},
	}, nil
}

// history returns a page of history, newest first, as messages.getHistory
// pages it: from the first message older than offsetID (the newest when 0),
// shifted by addOffset. A negative addOffset takes that many messages newer
// than the offset, which is how clients load forward and around a message.
func (h *Handler) history(ctx context.Context, self, peer int64, offsetID, addOffset, limit int) ([]teled.Message, error) {
	if addOffset >= 0 {
		msgs, err := h.db.GetHistory(ctx, self, peer, int64(offsetID), limit+addOffset)
		if err != nil {
			return nil, err
		}

		if addOffset >= len(msgs) {
			return nil, nil
		}

		return msgs[addOffset:], nil
	}

	newer := min(-addOffset, limit)

	var out []teled.Message

	if offsetID > 0 {
		after, err := h.db.GetHistoryAfter(ctx, self, peer, int64(offsetID)-1, newer)
		if err != nil {
			return nil, err
		}

		slices.Reverse(after)
		out = after
	}

	if rest := limit - newer; rest > 0 {
		older, err := h.db.GetHistory(ctx, self, peer, int64(offsetID), rest)
		if err != nil {
			return nil, err
		}

		out = append(out, older...)
	}

	return out, nil
}

// messagesGetSavedHistory returns the caller's Saved Messages (self-chat).
// Modern clients (e.g. Telegram Desktop) load Saved Messages through this RPC
// rather than messages.getHistory, so without it Saved Messages appears empty
// even though the messages are persisted.
func (h *Handler) messagesGetSavedHistory(ctx context.Context, req *tg.MessagesGetSavedHistoryRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	msgs, err := h.db.GetHistory(ctx, caller.ID, caller.ID, int64(req.OffsetID), limit)
	if err != nil {
		return nil, h.internal(ctx, "get saved history", err)
	}

	out := make([]tg.MessageClass, 0, len(msgs))
	for i := range msgs {
		out = append(out, dmMessage(msgs[i]))
	}

	return &tg.MessagesMessages{
		Messages: out,
		Users:    []tg.UserClass{h.tgUser(caller, true)},
	}, nil
}

// messagesSearch searches the caller's conversation with a peer for messages
// whose text matches the query. inputMessagesFilterPinned lists the caller's
// pinned messages instead, newest first.
func (h *Handler) messagesSearch(ctx context.Context, req *tg.MessagesSearchRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeerUser(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	var msgs []teled.Message

	if _, ok := req.Filter.(*tg.InputMessagesFilterPinned); ok {
		msgs, err = h.searchPinned(ctx, caller.ID, peer.ID, req.Q, limit)
	} else {
		msgs, err = h.db.SearchMessages(ctx, caller.ID, peer.ID, req.Q, limit)
	}

	if err != nil {
		return nil, h.internal(ctx, "search messages", err)
	}

	out := make([]tg.MessageClass, 0, len(msgs))
	for i := range msgs {
		out = append(out, dmMessage(msgs[i]))
	}

	return &tg.MessagesMessages{
		Messages: out,
		Users:    []tg.UserClass{h.tgUser(caller, true), h.tgUser(peer, false)},
	}, nil
}

// messagesSearchGlobal searches message text across the caller's dialogs,
// newest first. Results are paged by offset_id: only messages older than it are
// returned. Only DMs exist, so offset_rate and offset_peer are not needed.
func (h *Handler) messagesSearchGlobal(
	ctx context.Context, req *tg.MessagesSearchGlobalRequest,
) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	dialogs, err := h.db.GetDialogs(ctx, caller.ID, teled.AllFolders, dialogsDefaultLimit)
	if err != nil {
		return nil, h.internal(ctx, "search dialogs", err)
	}

	var (
		found []teled.Message
		count int // all matches, ignoring offset_id
		users = []tg.UserClass{h.tgUser(caller, true)}
	)

	for _, dl := range dialogs {
		// Only the newest historyMaxLimit matches per dialog are reachable.
		msgs, err := h.db.SearchMessages(ctx, caller.ID, dl.PeerUserID, req.Q, historyMaxLimit)
		if err != nil {
			return nil, h.internal(ctx, "search messages", err)
		}

		count += len(msgs)
		matched := false

		for _, m := range msgs {
			if req.OffsetID > 0 && m.LocalID >= int64(req.OffsetID) {
				continue
			}

			found = append(found, m)
			matched = true
		}

		if !matched || dl.PeerUserID == caller.ID {
			continue
		}

		peer, ok, err := h.db.UserByID(ctx, dl.PeerUserID)
		if err != nil {
			return nil, h.internal(ctx, "search peer", err)
		}

		if ok {
			users = append(users, h.tgUser(*peer, false))
		}
	}

	// Local ids are per account and grow over time, so they order by recency.
	sort.Slice(found, func(i, j int) bool { return found[i].LocalID > found[j].LocalID })

	more := len(found) > limit
	if more {
		found = found[:limit]
	}

	out := make([]tg.MessageClass, 0, len(found))
	for i := range found {
		out = append(out, dmMessage(found[i]))
	}

	if more || req.OffsetID > 0 {
		// A slice carries the total and lets the client page with offset_id.
		return &tg.MessagesMessagesSlice{Count: count, Messages: out, Users: users}, nil
	}

	return &tg.MessagesMessages{Messages: out, Users: users}, nil
}

// contactsResolveUsername resolves a username to a user peer.
func (h *Handler) contactsResolveUsername(ctx context.Context, req *tg.ContactsResolveUsernameRequest) (*tg.ContactsResolvedPeer, error) {
	if err := h.requireDB(); err != nil {
		return nil, err
	}

	u, ok, err := h.db.UserByUsername(ctx, req.Username)
	if err != nil {
		return nil, h.internal(ctx, "resolve username", err)
	}

	if !ok {
		return nil, tgerr.New(400, "USERNAME_NOT_OCCUPIED")
	}

	return &tg.ContactsResolvedPeer{
		Peer:  &tg.PeerUser{UserID: u.ID},
		Users: []tg.UserClass{h.tgUser(*u, false)},
	}, nil
}
