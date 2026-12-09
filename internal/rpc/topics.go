package rpc

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const (
	topicsDefaultLimit = 100
	topicTitleMaxRunes = 128
)

// tgTopic converts a forum topic as self sees it.
func tgTopic(c teled.Channel, t teled.Topic, self int64) *tg.ForumTopic {
	f := &tg.ForumTopic{
		ID:              int(t.ID),
		Date:            int(t.Date.Unix()),
		Peer:            &tg.PeerChannel{ChannelID: c.ID},
		Title:           t.Title,
		IconColor:       t.IconColor,
		TopMessage:      int(t.TopMessageID),
		ReadInboxMaxID:  int(t.ReadInboxMaxID),
		ReadOutboxMaxID: int(t.ReadOutboxMaxID),
		UnreadCount:     t.UnreadCount,
		FromID:          &tg.PeerUser{UserID: t.CreatorID},
		My:              t.CreatorID == self,
		Closed:          t.Closed,
	}
	f.SetFlags()

	return f
}

// forum resolves a peer that must be a forum.
func (h *Handler) forum(ctx context.Context, caller teled.User, in tg.InputPeerClass) (peerRef, error) {
	p, err := h.resolvePeer(ctx, caller, in)
	if err != nil {
		return peerRef{}, err
	}

	if !p.isChannel {
		return peerRef{}, tgerr.New(400, "PEER_ID_INVALID")
	}

	if err := p.readable(); err != nil {
		return peerRef{}, err
	}

	if !p.channel.Forum {
		return peerRef{}, tgerr.New(400, "CHANNEL_FORUM_MISSING")
	}

	return p, nil
}

// topic returns a topic of a forum as self sees it.
func (h *Handler) topic(ctx context.Context, self, channelID, id int64) (teled.Topic, bool, error) {
	topics, err := h.db.Topics(ctx, self, channelID)
	if err != nil {
		return teled.Topic{}, false, h.internal(ctx, "topics", err)
	}

	i := slices.IndexFunc(topics, func(t teled.Topic) bool { return t.ID == id })
	if i < 0 {
		return teled.Topic{}, false, nil
	}

	return topics[i], true, nil
}

// sendTopic returns the forum topic a message goes to: the one asked for,
// or the topic of the message replied to; 0 for General or outside a forum.
// A closed topic takes messages from admins and its creator only.
func (h *Handler) sendTopic(ctx context.Context, caller teled.User, out teled.ChannelOutgoing) (int64, error) {
	c, ok, err := h.db.ChannelByID(ctx, out.ChannelID)
	if err != nil {
		return 0, h.internal(ctx, "lookup channel", err)
	}

	if !ok || !c.Forum {
		return 0, nil
	}

	id := out.TopicID
	if id == 0 && out.ReplyToID != 0 {
		if m, ok := h.channelMessage(ctx, caller.ID, c.ID, out.ReplyToID); ok {
			id = m.TopicID
		}
	}

	if id == 0 {
		id = teled.GeneralTopicID
	}

	t, ok, err := h.topic(ctx, caller.ID, c.ID, id)
	if err != nil {
		return 0, err
	}

	if !ok {
		return 0, tgerr.New(400, "TOPIC_ID_INVALID")
	}

	if t.Closed && t.CreatorID != caller.ID {
		m, _, err := h.db.ChannelMember(ctx, c.ID, caller.ID)
		if err != nil {
			return 0, h.internal(ctx, "channel member", err)
		}

		if m.Role == teled.RoleMember {
			return 0, tgerr.New(400, "TOPIC_CLOSED")
		}
	}

	if id == teled.GeneralTopicID {
		return 0, nil
	}

	return id, nil
}

// forumTopics converts topics with their top messages and entities.
func (h *Handler) forumTopics(
	ctx context.Context, self int64, p peerRef, topics []teled.Topic, count int,
) (*tg.MessagesForumTopics, error) {
	ids := make([]int64, 0, len(topics))
	for _, t := range topics {
		if t.TopMessageID != 0 {
			ids = append(ids, t.TopMessageID)
		}
	}

	msgs, err := h.db.ChannelMessages(ctx, self, p.channel.ID, ids)
	if err != nil {
		return nil, h.internal(ctx, "top messages", err)
	}

	e := newEntities()
	e.peer(p.key)

	res := &tg.MessagesForumTopics{Count: count, Pts: p.channel.Pts}

	for _, t := range topics {
		res.Topics = append(res.Topics, tgTopic(p.channel, t, self))
		e.user(t.CreatorID)
	}

	for i := range msgs {
		res.Messages = append(res.Messages, messageOf(msgs[i]))
		e.message(msgs[i])
	}

	if res.Users, res.Chats, err = h.resolve(ctx, self, e); err != nil {
		return nil, h.internal(ctx, "topic entities", err)
	}

	return res, nil
}

// channelsToggleForum turns a supergroup into a forum or back.
func (h *Handler) channelsToggleForum(ctx context.Context, req *tg.ChannelsToggleForumRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if err := p.admin(); err != nil {
		return nil, err
	}

	if !p.channel.Megagroup {
		return nil, tgerr.New(400, "CHANNEL_INVALID")
	}

	if p.channel.Forum == req.Enabled {
		return nil, tgerr.New(400, "CHAT_NOT_MODIFIED")
	}

	if _, err := h.db.SetForum(ctx, p.channel.ID, req.Enabled); err != nil {
		return nil, h.internal(ctx, "set forum", err)
	}

	h.pushChannel(ctx, p.channel.ID, caller.ID, func(userID int64) (*tg.Updates, bool) {
		return h.channelUpdate(ctx, userID, p.channel.ID), true
	})

	return h.channelUpdate(ctx, caller.ID, p.channel.ID), nil
}

// messagesCreateForumTopic starts a topic with a topicCreate message.
func (h *Handler) messagesCreateForumTopic(ctx context.Context, req *tg.MessagesCreateForumTopicRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.forum(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if err := p.writable(); err != nil {
		return nil, err
	}

	title := strings.TrimSpace(req.Title)
	if title == "" || len([]rune(title)) > topicTitleMaxRunes {
		return nil, tgerr.New(400, "TOPIC_TITLE_EMPTY")
	}

	a := &tg.MessageActionTopicCreate{Title: title, IconColor: req.IconColor}
	a.SetFlags()

	out := teled.ChannelOutgoing{
		ChannelID: p.channel.ID, FromID: caller.ID, RandomID: req.RandomID, Action: encodeAction(a),
	}

	return h.deliverChannel(ctx, caller, out, func() (teled.ChannelSent, error) {
		return h.db.CreateTopic(ctx, out, title, req.IconColor)
	})
}

// messagesGetForumTopics lists the topics of a forum, those with the newest
// message first.
func (h *Handler) messagesGetForumTopics(ctx context.Context, req *tg.MessagesGetForumTopicsRequest) (*tg.MessagesForumTopics, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.forum(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	topics, err := h.db.Topics(ctx, caller.ID, p.channel.ID)
	if err != nil {
		return nil, h.internal(ctx, "topics", err)
	}

	if q := strings.ToLower(strings.TrimSpace(req.Q)); q != "" {
		topics = slices.DeleteFunc(topics, func(t teled.Topic) bool { return !strings.Contains(strings.ToLower(t.Title), q) })
	}

	count := len(topics)

	switch {
	case req.OffsetTopic != 0:
		if i := slices.IndexFunc(topics, func(t teled.Topic) bool { return t.ID == int64(req.OffsetTopic) }); i >= 0 {
			topics = topics[i+1:]
		}
	case req.OffsetID != 0:
		i := slices.IndexFunc(topics, func(t teled.Topic) bool { return t.TopMessageID < int64(req.OffsetID) })
		if i < 0 {
			i = len(topics)
		}

		topics = topics[i:]
	}

	limit := req.Limit
	if limit <= 0 || limit > topicsDefaultLimit {
		limit = topicsDefaultLimit
	}

	if len(topics) > limit {
		topics = topics[:limit]
	}

	return h.forumTopics(ctx, caller.ID, p, topics, count)
}

// messagesGetForumTopicsByID returns topics of a forum by id.
func (h *Handler) messagesGetForumTopicsByID(
	ctx context.Context, req *tg.MessagesGetForumTopicsByIDRequest,
) (*tg.MessagesForumTopics, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.forum(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	topics, err := h.db.Topics(ctx, caller.ID, p.channel.ID)
	if err != nil {
		return nil, h.internal(ctx, "topics", err)
	}

	topics = slices.DeleteFunc(topics, func(t teled.Topic) bool { return !slices.Contains(req.Topics, int(t.ID)) })

	return h.forumTopics(ctx, caller.ID, p, topics, len(topics))
}

// messagesEditForumTopic renames, closes or reopens a topic: an admin or
// the topic's creator.
func (h *Handler) messagesEditForumTopic(ctx context.Context, req *tg.MessagesEditForumTopicRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.forum(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if !p.isMember {
		return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
	}

	t, ok, err := h.topic(ctx, caller.ID, p.channel.ID, int64(req.TopicID))
	if err != nil {
		return nil, err
	}

	if !ok {
		return nil, tgerr.New(400, "TOPIC_ID_INVALID")
	}

	if t.CreatorID != caller.ID {
		if err := p.admin(); err != nil {
			return nil, err
		}
	}

	a := &tg.MessageActionTopicEdit{}

	var (
		title  *string
		closed *bool
	)

	if v, ok := req.GetTitle(); ok {
		v = strings.TrimSpace(v)
		if v == "" || len([]rune(v)) > topicTitleMaxRunes {
			return nil, tgerr.New(400, "TOPIC_TITLE_EMPTY")
		}

		title = &v
		a.SetTitle(v)
	}

	if v, ok := req.GetClosed(); ok {
		closed = &v
		a.SetClosed(v)
	}

	if title == nil && closed == nil {
		return nil, tgerr.New(400, "TOPIC_NOT_MODIFIED")
	}

	if err := h.db.EditTopic(ctx, p.channel.ID, t.ID, title, closed); err != nil {
		return nil, h.internal(ctx, "edit topic", err)
	}

	out := teled.ChannelOutgoing{
		ChannelID: p.channel.ID, FromID: caller.ID, RandomID: rand.Int64(), //nolint:gosec // not a secret
		Action: encodeAction(a),
	}
	if t.ID != teled.GeneralTopicID {
		out.TopicID = t.ID
	}

	return h.deliverChannel(ctx, caller, out, func() (teled.ChannelSent, error) {
		return h.db.SendChannelMessage(ctx, out)
	})
}

// messagesGetReplies returns the messages of a forum topic.
func (h *Handler) messagesGetReplies(ctx context.Context, req *tg.MessagesGetRepliesRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	if !p.isChannel || !p.channel.Forum {
		return nil, tgerr.New(400, "MSG_ID_INVALID")
	}

	if _, ok, err := h.topic(ctx, caller.ID, p.channel.ID, int64(req.MsgID)); err != nil || !ok {
		if err != nil {
			return nil, err
		}

		return nil, tgerr.New(400, "MSG_ID_INVALID")
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	msgs, err := h.history(ctx, caller.ID, p.key, int64(req.MsgID), req.OffsetID, req.AddOffset, limit)
	if err != nil {
		return nil, h.internal(ctx, "topic history", err)
	}

	msgs = slices.DeleteFunc(msgs, func(m teled.Message) bool {
		return (req.MinID > 0 && m.LocalID <= int64(req.MinID)) || (req.MaxID > 0 && m.LocalID >= int64(req.MaxID))
	})

	return h.channelMessages(ctx, caller.ID, p, msgs)
}

// messagesReadDiscussion marks a forum topic read.
func (h *Handler) messagesReadDiscussion(ctx context.Context, req *tg.MessagesReadDiscussionRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.forum(ctx, caller, req.Peer)
	if err != nil {
		return false, err
	}

	if !p.isMember {
		return false, tgerr.New(400, "CHANNEL_PRIVATE")
	}

	res, err := h.db.ReadTopic(ctx, p.channel.ID, int64(req.MsgID), caller.ID, int64(req.ReadMaxID))
	if errors.Is(err, teled.ErrTopicID) {
		return false, tgerr.New(400, "MSG_ID_INVALID")
	}

	if err != nil {
		return false, h.internal(ctx, "read topic", err)
	}

	now := int(time.Now().Unix())
	e := newEntities()
	e.peer(p.key)

	inbox := &tg.UpdateReadChannelDiscussionInbox{ChannelID: p.channel.ID, TopMsgID: req.MsgID, ReadMaxID: int(res.MaxID)}
	inbox.SetFlags()
	h.pushWith(ctx, caller.ID, now, e, inbox)

	for _, rc := range res.Receipts {
		h.pushWith(ctx, rc.UserID, now, e, &tg.UpdateReadChannelDiscussionOutbox{
			ChannelID: p.channel.ID, TopMsgID: req.MsgID, ReadMaxID: int(rc.MaxID),
		})
	}

	return true, nil
}
