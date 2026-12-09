package rpc

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// channelByID resolves a channel the server names, such as a linked chat.
func (h *Handler) channelByID(ctx context.Context, caller teled.User, id int64) (peerRef, error) {
	c, ok, err := h.db.ChannelByID(ctx, id)
	if err != nil {
		return peerRef{}, h.internal(ctx, "lookup channel", err)
	}

	if !ok {
		return peerRef{}, tgerr.New(400, "CHANNEL_INVALID")
	}

	return h.channelRef(ctx, caller, id, c.AccessHash)
}

// thread resolves the reply thread msgID of a peer: a forum topic, the
// replies to a message of a supergroup, or the comments of a channel post.
// The comments live in the channel's discussion group, under the post's
// copy (root); post is their thread for a post, nil otherwise.
func (h *Handler) thread(
	ctx context.Context, caller teled.User, p peerRef, msgID int64,
) (group peerRef, root int64, post *teled.Discussion, err error) {
	if !p.isChannel {
		return peerRef{}, 0, nil, tgerr.New(400, "MSG_ID_INVALID")
	}

	if !p.channel.Megagroup {
		threads, err := h.db.Discussions(ctx, caller.ID, p.channel.ID, []int64{msgID})
		if err != nil {
			return peerRef{}, 0, nil, h.internal(ctx, "discussions", err)
		}

		if len(threads) == 0 {
			return peerRef{}, 0, nil, tgerr.New(400, "MSG_ID_INVALID")
		}

		g, err := h.channelByID(ctx, caller, threads[0].GroupID)
		if err != nil {
			return peerRef{}, 0, nil, err
		}

		return g, threads[0].RootID, &threads[0], nil
	}

	if p.channel.Forum {
		_, ok, err := h.topic(ctx, caller.ID, p.channel.ID, msgID)
		if err != nil {
			return peerRef{}, 0, nil, err
		}

		if !ok {
			return peerRef{}, 0, nil, tgerr.New(400, "MSG_ID_INVALID")
		}

		return p, msgID, nil, nil
	}

	if _, ok := h.channelMessage(ctx, caller.ID, p.channel.ID, msgID); !ok {
		return peerRef{}, 0, nil, tgerr.New(400, "MSG_ID_INVALID")
	}

	return p, msgID, nil, nil
}

// messagesGetReplies returns the messages of a reply thread: a forum topic,
// the replies to a message, or the comments of a post.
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

	g, root, _, err := h.thread(ctx, caller, p, int64(req.MsgID))
	if err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > historyMaxLimit {
		limit = historyDefaultLimit
	}

	msgs, err := h.history(ctx, caller.ID, g.key, root, req.OffsetID, req.AddOffset, limit)
	if err != nil {
		return nil, h.internal(ctx, "thread history", err)
	}

	msgs = slices.DeleteFunc(msgs, func(m teled.Message) bool {
		return (req.MinID > 0 && m.LocalID <= int64(req.MinID)) || (req.MaxID > 0 && m.LocalID >= int64(req.MaxID))
	})

	return h.channelMessages(ctx, caller.ID, g, msgs)
}

// messagesGetDiscussionMessage returns the first message of a reply thread
// with its read state: for a channel post, its copy in the discussion
// group.
func (h *Handler) messagesGetDiscussionMessage(
	ctx context.Context, req *tg.MessagesGetDiscussionMessageRequest,
) (*tg.MessagesDiscussionMessage, error) {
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

	g, root, post, err := h.thread(ctx, caller, p, int64(req.MsgID))
	if err != nil {
		return nil, err
	}

	first, ok := h.channelMessage(ctx, caller.ID, g.channel.ID, root)
	if !ok {
		return nil, tgerr.New(400, "MSG_ID_INVALID")
	}

	res := &tg.MessagesDiscussionMessage{}

	if post != nil {
		res.MaxID, res.ReadInboxMaxID = int(post.MaxID), int(post.ReadMaxID)
	} else {
		last, err := h.db.ChannelHistory(ctx, caller.ID, g.channel.ID, root, 0, 1)
		if err != nil {
			return nil, h.internal(ctx, "thread history", err)
		}

		if len(last) > 0 {
			res.MaxID = int(last[0].LocalID)
		}

		res.ReadInboxMaxID = min(res.MaxID, int(g.member.ReadInboxMaxID))
	}

	unread, err := h.db.ChannelHistoryAfter(ctx, caller.ID, g.channel.ID, root, int64(res.ReadInboxMaxID), historyMaxLimit)
	if err != nil {
		return nil, h.internal(ctx, "thread unread", err)
	}

	for _, m := range unread {
		if !m.Out {
			res.UnreadCount++
		}
	}

	res.SetFlags()

	msgs, err := h.messagesOf(ctx, caller.ID, g.key, []teled.Message{first})
	if err != nil {
		return nil, err
	}

	res.Messages, res.Users, res.Chats = msgs.Messages, msgs.Users, msgs.Chats

	return res, nil
}

// messagesReadDiscussion marks a reply thread read: a forum topic, the
// replies to a message or the comments of a post.
func (h *Handler) messagesReadDiscussion(ctx context.Context, req *tg.MessagesReadDiscussionRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return false, err
	}

	if err := p.readable(); err != nil {
		return false, err
	}

	g, root, post, err := h.thread(ctx, caller, p, int64(req.MsgID))
	if err != nil {
		return false, err
	}

	if !g.isMember {
		return false, tgerr.New(400, "CHANNEL_PRIVATE")
	}

	res, err := h.db.ReadTopic(ctx, g.channel.ID, root, caller.ID, int64(req.ReadMaxID))
	if errors.Is(err, teled.ErrTopicID) {
		return false, tgerr.New(400, "MSG_ID_INVALID")
	}

	if err != nil {
		return false, h.internal(ctx, "read thread", err)
	}

	now := int(time.Now().Unix())
	e := newEntities()
	e.peer(g.key)

	inbox := &tg.UpdateReadChannelDiscussionInbox{ChannelID: g.channel.ID, TopMsgID: int(root), ReadMaxID: int(res.MaxID)}

	if post != nil {
		e.peer(p.key)
		inbox.SetBroadcastID(p.channel.ID)
		inbox.SetBroadcastPost(req.MsgID)
	}

	inbox.SetFlags()
	h.pushWith(ctx, caller.ID, now, e, inbox)

	for _, rc := range res.Receipts {
		h.pushWith(ctx, rc.UserID, now, e, &tg.UpdateReadChannelDiscussionOutbox{
			ChannelID: g.channel.ID, TopMsgID: int(root), ReadMaxID: int(rc.MaxID),
		})
	}

	return true, nil
}

// channelsSetDiscussionGroup links a broadcast channel with a supergroup
// for comments, or unlinks it: an admin of both.
func (h *Handler) channelsSetDiscussionGroup(ctx context.Context, req *tg.ChannelsSetDiscussionGroupRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	b, err := h.inputChannel(ctx, caller, req.Broadcast)
	if err != nil {
		return false, err
	}

	if err := b.admin(); err != nil {
		return false, err
	}

	if b.channel.Megagroup {
		return false, tgerr.New(400, "BROADCAST_ID_INVALID")
	}

	var groupID int64

	if _, empty := req.Group.(*tg.InputChannelEmpty); !empty {
		g, err := h.inputChannel(ctx, caller, req.Group)
		if err != nil {
			return false, err
		}

		if err := g.admin(); err != nil {
			return false, err
		}

		if !g.channel.Megagroup || g.channel.Forum {
			return false, tgerr.New(400, "MEGAGROUP_ID_INVALID")
		}

		groupID = g.channel.ID
	}

	if groupID == b.channel.LinkedChatID {
		return false, tgerr.New(400, "LINK_NOT_MODIFIED")
	}

	if err := h.db.SetLinkedChat(ctx, b.channel.ID, groupID); err != nil {
		return false, h.internal(ctx, "link chat", err)
	}

	for _, id := range []int64{b.channel.ID, groupID, b.channel.LinkedChatID} {
		if id == 0 {
			continue
		}

		h.pushChannel(ctx, id, 0, func(userID int64) (*tg.Updates, bool) {
			return h.channelUpdate(ctx, userID, id), true
		})
	}

	return true, nil
}

// channelsGetGroupsForDiscussion lists the supergroups the caller may link
// to a channel: those they administer.
func (h *Handler) channelsGetGroupsForDiscussion(ctx context.Context) (tg.MessagesChatsClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	dialogs, err := h.db.ChannelDialogs(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "channel dialogs", err)
	}

	res := &tg.MessagesChats{}

	for _, d := range dialogs {
		if d.Channel.Megagroup && !d.Channel.Forum && d.Member.Role != teled.RoleMember {
			res.Chats = append(res.Chats, tgChannel(d.Channel, d.Member, true))
		}
	}

	return res, nil
}
