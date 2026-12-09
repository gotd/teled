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

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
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

	if peer.isChannel {
		if err := peer.writable(); err != nil {
			return nil, err
		}

		return h.sendChannel(ctx, caller, teled.ChannelOutgoing{
			ChannelID: peer.channel.ID, FromID: caller.ID, Text: req.Message, Entities: entities,
			RandomID: req.RandomID, ReplyToID: replyToID(req.ReplyTo), ReplyMarkup: markup,
			TopicID: replyTop(req.ReplyTo),
		})
	}

	sent, err := h.db.SendMessage(ctx, teled.Outgoing{
		FromID:         caller.ID,
		PeerID:         peer.key,
		Text:           req.Message,
		Entities:       entities,
		RandomID:       req.RandomID,
		ReplyToLocalID: replyToID(req.ReplyTo),
		ReplyMarkup:    markup,
	})
	if err != nil {
		if errors.Is(err, teled.ErrChatID) {
			return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
		}

		return nil, h.internal(ctx, "send message", err)
	}

	h.deliver(ctx, sent)

	// BotFather answers DMs to it inline: its replies are persisted and pushed
	// before this RPC returns, so they are immediately visible in history.
	if !peer.isChat && peer.user.ID == teled.BotFatherID {
		h.handleBotFather(ctx, caller, peer.user, req.Message)
	}

	return h.sentUpdates(ctx, caller.ID, sent, req.RandomID)
}

// sentUpdates is the sender's result of a sent message.
func (h *Handler) sentUpdates(ctx context.Context, self int64, sent teled.SentMessage, randomID int64) (*tg.Updates, error) {
	m, ok, err := h.db.MessageByGlobal(ctx, self, sent.GlobalID)
	if err != nil {
		return nil, h.internal(ctx, "sent message", err)
	}

	if !ok {
		return nil, h.internal(ctx, "sent message", errors.New("no copy"))
	}

	u, err := h.updatesFor(ctx, self, int(sent.Date.Unix()), []teled.Message{m},
		&tg.UpdateMessageID{ID: int(sent.SenderLocalID), RandomID: randomID},
		&tg.UpdateNewMessage{Message: messageOf(m), Pts: sent.SenderPts, PtsCount: 1},
	)
	if err != nil {
		return nil, h.internal(ctx, "sent entities", err)
	}

	return u, nil
}

// replyTop returns the forum topic a message is sent to, 0 when not given.
func replyTop(r tg.InputReplyToClass) int64 {
	if r, ok := r.(*tg.InputReplyToMessage); ok {
		return int64(r.TopMsgID)
	}

	return 0
}

// replyToID returns the id of the message replied to, 0 when not a reply.
func replyToID(r tg.InputReplyToClass) int64 {
	if r, ok := r.(*tg.InputReplyToMessage); ok {
		return int64(r.ReplyToMsgID)
	}

	return 0
}

// push best-effort delivers updates to a user's live sessions.
func (h *Handler) push(ctx context.Context, userID int64, users []tg.UserClass, date int, updates ...tg.UpdateClass) {
	h.pushUpdates(ctx, userID, &tg.Updates{Updates: updates, Users: users, Date: date})
}

// pushUpdates best-effort delivers an updates container to a user's live
// sessions.
func (h *Handler) pushUpdates(ctx context.Context, userID int64, wrap *tg.Updates) {
	server := serverFrom(ctx)
	sessions := h.sessions.get(userID)

	if server == nil || len(sessions) == 0 {
		return
	}

	for _, s := range sessions {
		if err := server.Send(ctx, s, proto.MessageFromServer, wrap); err != nil {
			// The connection is gone (client disconnected); drop the stale session
			// so we stop pushing to it. It re-registers on the next request.
			log.For(h.lg).Debug(ctx, "push failed; dropping dead session", log.Error(err))
			h.sessions.untrack(userID, s.ID)
		}
	}
}

// deliver best-effort pushes a new message to the recipients' live sessions,
// each with their own copy.
func (h *Handler) deliver(ctx context.Context, sent teled.SentMessage) {
	for _, rc := range sent.Recipients {
		m, ok, err := h.db.MessageByGlobal(ctx, rc.UserID, sent.GlobalID)
		if err != nil || !ok {
			log.For(h.lg).Error(ctx, "deliver", log.Error(err), log.Int64("user", rc.UserID))

			continue
		}

		updates := []tg.UpdateClass{&tg.UpdateNewMessage{Message: messageOf(m), Pts: rc.Pts, PtsCount: 1}}

		// The message took the chat out of the recipient's archive.
		if rc.FolderPts != 0 {
			updates = append(updates, folderUpdate(
				[]teled.FolderPeer{{Peer: m.Peer, FolderID: teled.FolderMain}}, rc.FolderPts, 1,
			))
		}

		u, err := h.updatesFor(ctx, rc.UserID, int(sent.Date.Unix()), []teled.Message{m}, updates...)
		if err != nil {
			log.For(h.lg).Error(ctx, "deliver entities", log.Error(err))

			continue
		}

		h.pushUpdates(ctx, rc.UserID, u)
	}
}

// messagesGetHistory returns the conversation with a peer, newest first.
func (h *Handler) messagesGetHistory(ctx context.Context, req *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if err := peer.readable(); err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	msgs, err := h.history(ctx, caller.ID, peer.key, 0, req.OffsetID, req.AddOffset, limit)
	if err != nil {
		return nil, h.internal(ctx, "get history", err)
	}

	msgs = slices.DeleteFunc(msgs, func(m teled.Message) bool {
		return (req.MinID > 0 && m.LocalID <= int64(req.MinID)) || (req.MaxID > 0 && m.LocalID >= int64(req.MaxID))
	})

	if peer.isChannel {
		return h.channelMessages(ctx, caller.ID, peer, msgs)
	}

	return h.messagesOf(ctx, caller.ID, peer.key, msgs)
}

// messagesOf converts messages for self with the users and groups they
// mention; peer is a conversation to include even with no messages.
func (h *Handler) messagesOf(ctx context.Context, self, peer int64, msgs []teled.Message) (*tg.MessagesMessages, error) {
	e := newEntities()
	e.peer(peer)

	out := make([]tg.MessageClass, 0, len(msgs))
	for i := range msgs {
		out = append(out, messageOf(msgs[i]))
		e.message(msgs[i])
	}

	users, chats, err := h.resolve(ctx, self, e)
	if err != nil {
		return nil, h.internal(ctx, "messages entities", err)
	}

	return &tg.MessagesMessages{Messages: out, Users: users, Chats: chats}, nil
}

// older returns messages older than offsetID, newest first; a topic other
// than 0 keeps the messages of that forum topic.
func (h *Handler) older(ctx context.Context, self, peer, topic, offsetID int64, limit int) ([]teled.Message, error) {
	if channelID, ok := teled.PeerChannel(peer); ok {
		return h.db.ChannelHistory(ctx, self, channelID, topic, offsetID, limit)
	}

	return h.db.GetHistory(ctx, self, peer, offsetID, limit)
}

// newer returns messages newer than minID, oldest first; topic as in older.
func (h *Handler) newer(ctx context.Context, self, peer, topic, minID int64, limit int) ([]teled.Message, error) {
	if channelID, ok := teled.PeerChannel(peer); ok {
		return h.db.ChannelHistoryAfter(ctx, self, channelID, topic, minID, limit)
	}

	return h.db.GetHistoryAfter(ctx, self, peer, minID, limit)
}

// history returns a page of history, newest first, as messages.getHistory
// pages it: from the first message older than offsetID (the newest when 0),
// shifted by addOffset. A negative addOffset takes that many messages newer
// than the offset, which is how clients load forward and around a message.
func (h *Handler) history(ctx context.Context, self, peer, topic int64, offsetID, addOffset, limit int) ([]teled.Message, error) {
	if addOffset >= 0 {
		msgs, err := h.older(ctx, self, peer, topic, int64(offsetID), limit+addOffset)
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
		after, err := h.newer(ctx, self, peer, topic, int64(offsetID)-1, newer)
		if err != nil {
			return nil, err
		}

		slices.Reverse(after)
		out = after
	}

	if rest := limit - newer; rest > 0 {
		older, err := h.older(ctx, self, peer, topic, int64(offsetID), rest)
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

	return h.messagesOf(ctx, caller.ID, caller.ID, msgs)
}

// messagesSearch searches the caller's conversation with a peer for messages
// whose text matches the query. inputMessagesFilterPinned lists the caller's
// pinned messages instead, newest first.
func (h *Handler) messagesSearch(ctx context.Context, req *tg.MessagesSearchRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	if err := peer.readable(); err != nil {
		return nil, err
	}

	var msgs []teled.Message

	_, pinned := req.Filter.(*tg.InputMessagesFilterPinned)

	switch {
	case peer.isChannel && pinned:
		msgs, err = h.db.ChannelPinned(ctx, caller.ID, peer.channel.ID, limit)
	case peer.isChannel:
		msgs, err = h.db.SearchChannel(ctx, caller.ID, peer.channel.ID, req.Q, limit)
	case pinned:
		msgs, err = h.searchPinned(ctx, caller.ID, peer.key, req.Q, limit)
	default:
		msgs, err = h.db.SearchMessages(ctx, caller.ID, peer.key, req.Q, limit)
	}

	if err != nil {
		return nil, h.internal(ctx, "search messages", err)
	}

	if peer.isChannel {
		return h.channelMessages(ctx, caller.ID, peer, msgs)
	}

	return h.messagesOf(ctx, caller.ID, peer.key, msgs)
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
	)

	for _, dl := range dialogs {
		// Only the newest historyMaxLimit matches per dialog are reachable.
		msgs, err := h.db.SearchMessages(ctx, caller.ID, dl.Peer, req.Q, historyMaxLimit)
		if err != nil {
			return nil, h.internal(ctx, "search messages", err)
		}

		count += len(msgs)

		for _, m := range msgs {
			if req.OffsetID > 0 && m.LocalID >= int64(req.OffsetID) {
				continue
			}

			found = append(found, m)
		}
	}

	// Local ids are per account and grow over time, so they order by recency.
	sort.Slice(found, func(i, j int) bool { return found[i].LocalID > found[j].LocalID })

	more := len(found) > limit
	if more {
		found = found[:limit]
	}

	res, err := h.messagesOf(ctx, caller.ID, caller.ID, found)
	if err != nil {
		return nil, err
	}

	if more || req.OffsetID > 0 {
		// A slice carries the total and lets the client page with offset_id.
		return &tg.MessagesMessagesSlice{Count: count, Messages: res.Messages, Users: res.Users, Chats: res.Chats}, nil
	}

	return res, nil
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
		return h.resolveChannelUsername(ctx, req.Username)
	}

	return &tg.ContactsResolvedPeer{
		Peer:  &tg.PeerUser{UserID: u.ID},
		Users: []tg.UserClass{h.tgUser(*u, false)},
	}, nil
}
