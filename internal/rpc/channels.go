package rpc

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/gotd/log"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const (
	channelAboutMax         = 255
	channelDifferenceLimit  = 100
	channelDifferenceWait   = 30 // seconds a client waits before polling again
	channelParticipantsMax  = 200
	channelUsernameMinRunes = 5
)

// adminRights are the rights of the creator and of admins.
func adminRights(c teled.Channel) tg.ChatAdminRights {
	r := tg.ChatAdminRights{
		ChangeInfo: true, DeleteMessages: true, BanUsers: true, InviteUsers: true, PinMessages: true,
		PostMessages: !c.Megagroup, EditMessages: !c.Megagroup,
	}
	r.SetFlags()

	return r
}

// tgChannel converts a channel as a user sees it: a private channel they are
// not in is forbidden.
func tgChannel(c teled.Channel, m teled.ChannelMember, member bool) tg.ChatClass {
	if !member && c.Username == "" {
		f := &tg.ChannelForbidden{ID: c.ID, AccessHash: c.AccessHash, Title: c.Title, Broadcast: !c.Megagroup, Megagroup: c.Megagroup}
		f.SetFlags()

		return f
	}

	ch := &tg.Channel{
		ID:                c.ID,
		AccessHash:        c.AccessHash,
		Title:             c.Title,
		Photo:             &tg.ChatPhotoEmpty{},
		Date:              int(c.Date.Unix()),
		Broadcast:         !c.Megagroup,
		Megagroup:         c.Megagroup,
		Left:              !member,
		Creator:           member && m.Role == teled.RoleCreator,
		ParticipantsCount: c.Members,
		Username:          c.Username,
		Forum:             c.Forum,
		HasLink:           c.LinkedChatID != 0,
	}

	if member && m.Role != teled.RoleMember {
		ch.SetAdminRights(adminRights(c))
	}

	ch.SetFlags()

	return ch
}

// channelRef resolves a channel by id and access hash.
func (h *Handler) channelRef(ctx context.Context, caller teled.User, id, accessHash int64) (peerRef, error) {
	c, ok, err := h.db.ChannelByID(ctx, id)
	if err != nil {
		return peerRef{}, h.internal(ctx, "lookup channel", err)
	}

	if !ok || c.AccessHash != accessHash {
		return peerRef{}, tgerr.New(400, "CHANNEL_INVALID")
	}

	m, member, err := h.db.ChannelMember(ctx, id, caller.ID)
	if err != nil {
		return peerRef{}, h.internal(ctx, "channel member", err)
	}

	return peerRef{key: teled.ChannelPeer(id), channel: c, member: m, isChannel: true, isMember: member}, nil
}

// inputChannel resolves an InputChannel.
func (h *Handler) inputChannel(ctx context.Context, caller teled.User, in tg.InputChannelClass) (peerRef, error) {
	c, ok := in.(*tg.InputChannel)
	if !ok {
		return peerRef{}, tgerr.New(400, "CHANNEL_INVALID")
	}

	return h.channelRef(ctx, caller, c.ChannelID, c.AccessHash)
}

// readable fails with CHANNEL_PRIVATE when the caller may not read the
// channel: it is private and they are not in it.
func (p peerRef) readable() error {
	if p.isChannel && !p.isMember && p.channel.Username == "" {
		return tgerr.New(400, "CHANNEL_PRIVATE")
	}

	return nil
}

// writable fails when the caller may not post to the channel.
func (p peerRef) writable() error {
	if !p.isMember {
		return tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
	}

	if !p.member.CanPost(p.channel) {
		return tgerr.New(403, "CHAT_ADMIN_REQUIRED")
	}

	return nil
}

// admin fails unless the caller is an admin of the channel.
func (p peerRef) admin() error {
	if !p.isMember || p.member.Role == teled.RoleMember {
		return tgerr.New(400, "CHAT_ADMIN_REQUIRED")
	}

	return nil
}

// members returns every member of a channel.
func (h *Handler) members(ctx context.Context, channelID int64) ([]teled.ChannelMember, error) {
	return h.db.ChannelMembers(ctx, channelID, 0, 1<<30)
}

// pushChannel best-effort pushes to every member updates built for them.
func (h *Handler) pushChannel(ctx context.Context, channelID, skip int64, build func(userID int64) (*tg.Updates, bool)) {
	members, err := h.members(ctx, channelID)
	if err != nil {
		log.For(h.lg).Error(ctx, "channel members", log.Error(err))

		return
	}

	for _, m := range members {
		if m.UserID == skip {
			continue
		}

		if u, ok := build(m.UserID); ok {
			h.pushUpdates(ctx, m.UserID, u)
		}
	}
}

// channelMessage returns one message of a channel as userID sees it.
func (h *Handler) channelMessage(ctx context.Context, userID, channelID, id int64) (teled.Message, bool) {
	msgs, err := h.db.ChannelMessages(ctx, userID, channelID, []int64{id})
	if err != nil || len(msgs) == 0 {
		return teled.Message{}, false
	}

	h.discussions(ctx, userID, msgs)

	return msgs[0], true
}

// discussions sets the comment threads of the posts among msgs, which are
// of one channel.
func (h *Handler) discussions(ctx context.Context, self int64, msgs []teled.Message) {
	if len(msgs) == 0 || !msgs[0].Post {
		return
	}

	channelID, ok := teled.PeerChannel(msgs[0].Peer)
	if !ok {
		return
	}

	ids := make([]int64, 0, len(msgs))
	for _, m := range msgs {
		ids = append(ids, m.LocalID)
	}

	threads, err := h.db.Discussions(ctx, self, channelID, ids)
	if err != nil {
		log.For(h.lg).Error(ctx, "discussions", log.Error(err))

		return
	}

	for i := range msgs {
		for j := range threads {
			if threads[j].PostID == msgs[i].LocalID {
				msgs[i].Replies = &threads[j]
			}
		}
	}
}

// sendChannel posts a message to a channel, delivers it to the members and
// returns the sender's updates.
// out.TopicID is the forum topic asked for (top_msg_id), 0 to take the
// topic of the message replied to.
func (h *Handler) sendChannel(ctx context.Context, caller teled.User, out teled.ChannelOutgoing) (*tg.Updates, error) {
	topic, err := h.sendTopic(ctx, caller, out)
	if err != nil {
		return nil, err
	}

	out.TopicID = topic

	return h.deliverChannel(ctx, caller, out, func() (teled.ChannelSent, error) {
		return h.db.SendChannelMessage(ctx, out)
	})
}

// deliverChannel persists a channel message with persist, delivers it to the
// members and returns the sender's updates.
func (h *Handler) deliverChannel(
	ctx context.Context, caller teled.User, out teled.ChannelOutgoing, persist func() (teled.ChannelSent, error),
) (*tg.Updates, error) {
	sent, err := persist()
	if err != nil {
		if errors.Is(err, teled.ErrNotMember) {
			return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
		}

		return nil, h.internal(ctx, "send channel message", err)
	}

	h.copyToDiscussion(ctx, out, sent)

	update := h.newChannelMessage(ctx, out.ChannelID, sent)
	h.pushChannel(ctx, out.ChannelID, caller.ID, update)

	u, ok := update(caller.ID)
	if !ok {
		return nil, h.internal(ctx, "sent channel message", errors.New("no message"))
	}

	u.Updates = append([]tg.UpdateClass{&tg.UpdateMessageID{ID: int(sent.ID), RandomID: out.RandomID}}, u.Updates...)

	return u, nil
}

// newChannelMessage builds the updateNewChannelMessage of a sent message for
// each member.
func (h *Handler) newChannelMessage(ctx context.Context, channelID int64, sent teled.ChannelSent) func(userID int64) (*tg.Updates, bool) {
	date := int(sent.Date.Unix())

	return func(userID int64) (*tg.Updates, bool) {
		m, ok := h.channelMessage(ctx, userID, channelID, sent.ID)
		if !ok {
			return nil, false
		}

		u, err := h.updatesFor(ctx, userID, date, []teled.Message{m},
			&tg.UpdateNewChannelMessage{Message: messageOf(m), Pts: sent.Pts, PtsCount: 1})

		return u, err == nil
	}
}

// copyToDiscussion copies a new post of a broadcast channel to its
// discussion group, where the copy starts the post's comment thread.
func (h *Handler) copyToDiscussion(ctx context.Context, out teled.ChannelOutgoing, sent teled.ChannelSent) {
	c, ok, err := h.db.ChannelByID(ctx, out.ChannelID)
	if err != nil || !ok || c.Megagroup || c.LinkedChatID == 0 || out.Action != nil {
		return
	}

	group, ok, err := h.db.ChannelByID(ctx, c.LinkedChatID)
	if err != nil || !ok {
		return
	}

	copied, err := h.db.SendChannelMessage(ctx, teled.ChannelOutgoing{
		ChannelID: group.ID, FromID: group.CreatorID, Text: out.Text, Entities: out.Entities,
		RandomID: rand.Int64(), MediaFileID: out.MediaFileID, //nolint:gosec // not a secret
		FwdFromChannelID: c.ID, FwdChannelPost: sent.ID, FwdDate: sent.Date,
	})
	if err != nil {
		log.For(h.lg).Error(ctx, "copy to discussion", log.Error(err))

		return
	}

	h.pushChannel(ctx, group.ID, 0, h.newChannelMessage(ctx, group.ID, copied))
}

// channelService posts a service message with an action.
func (h *Handler) channelService(ctx context.Context, caller teled.User, channelID int64, a tg.MessageActionClass) (*tg.Updates, error) {
	return h.sendChannel(ctx, caller, teled.ChannelOutgoing{
		ChannelID: channelID, FromID: caller.ID, RandomID: rand.Int64(), //nolint:gosec // not a secret
		Action: encodeAction(a),
	})
}

// channelUpdate is an updateChannel container telling userID to refetch the
// channel.
func (h *Handler) channelUpdate(ctx context.Context, userID, channelID int64) *tg.Updates {
	e := newEntities()
	e.peer(teled.ChannelPeer(channelID))

	users, chats, err := h.resolve(ctx, userID, e)
	if err != nil {
		log.For(h.lg).Error(ctx, "channel entities", log.Error(err))
	}

	return &tg.Updates{
		Updates: []tg.UpdateClass{&tg.UpdateChannel{ChannelID: channelID}},
		Users:   users, Chats: chats, Date: int(time.Now().Unix()),
	}
}

// channelsCreateChannel creates a broadcast channel or a supergroup.
func (h *Handler) channelsCreateChannel(ctx context.Context, req *tg.ChannelsCreateChannelRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	title, err := validTitle(req.Title)
	if err != nil {
		return nil, err
	}

	if len([]rune(req.About)) > channelAboutMax {
		return nil, tgerr.New(400, "CHAT_ABOUT_TOO_LONG")
	}

	c, err := h.db.CreateChannel(ctx, caller.ID, title, req.About, req.Megagroup)
	if err != nil {
		return nil, h.internal(ctx, "create channel", err)
	}

	u, err := h.channelService(ctx, caller, c.ID, &tg.MessageActionChannelCreate{Title: title})
	if err != nil {
		return nil, err
	}

	u.Updates = append([]tg.UpdateClass{&tg.UpdateChannel{ChannelID: c.ID}}, u.Updates...)

	return u, nil
}

// channelsGetChannels returns channels by id.
func (h *Handler) channelsGetChannels(ctx context.Context, ids []tg.InputChannelClass) (tg.MessagesChatsClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	out := &tg.MessagesChats{}

	for _, in := range ids {
		p, err := h.inputChannel(ctx, caller, in)
		if err != nil {
			return nil, err
		}

		out.Chats = append(out.Chats, tgChannel(p.channel, p.member, p.isMember))
	}

	return out, nil
}

// channelsGetFullChannel returns a channel with its read state.
func (h *Handler) channelsGetFullChannel(ctx context.Context, in tg.InputChannelClass) (*tg.MessagesChatFull, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, in)
	if err != nil {
		return nil, err
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	c := p.channel
	full := &tg.ChannelFull{
		ID:                  c.ID,
		About:               c.About,
		ParticipantsCount:   c.Members,
		ReadInboxMaxID:      int(p.member.ReadInboxMaxID),
		ReadOutboxMaxID:     int(p.member.ReadOutboxMaxID),
		ChatPhoto:           &tg.PhotoEmpty{},
		NotifySettings:      tg.PeerNotifySettings{},
		Pts:                 c.Pts,
		CanViewParticipants: c.Megagroup || p.member.Role != teled.RoleMember,
		CanSetUsername:      p.member.Role == teled.RoleCreator,
	}

	if c.LinkedChatID != 0 {
		full.SetLinkedChatID(c.LinkedChatID)
	}

	if pinned, err := h.db.ChannelPinned(ctx, caller.ID, c.ID, 1); err == nil && len(pinned) > 0 {
		full.PinnedMsgID = int(pinned[0].LocalID)
	}

	if p.isMember {
		dialogs, err := h.db.ChannelDialogs(ctx, caller.ID)
		if err != nil {
			return nil, h.internal(ctx, "channel dialogs", err)
		}

		for _, d := range dialogs {
			if d.Channel.ID == c.ID {
				full.UnreadCount = d.UnreadCount
			}
		}
	}

	if folders, err := h.db.DialogFolders(ctx, caller.ID); err == nil {
		full.FolderID = folders[p.key]
	}

	full.SetFlags()

	e := newEntities()
	e.peer(p.key)

	if c.LinkedChatID != 0 {
		e.peer(teled.ChannelPeer(c.LinkedChatID))
	}

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "full channel entities", err)
	}

	return &tg.MessagesChatFull{FullChat: full, Chats: chats, Users: users}, nil
}

// join adds a user to a channel; a supergroup gets a service message.
func (h *Handler) join(ctx context.Context, actor teled.User, p peerRef, user teled.User) (*tg.Updates, error) {
	if _, err := h.db.JoinChannel(ctx, p.channel.ID, user.ID, actor.ID); err != nil {
		if errors.Is(err, teled.ErrChatMember) {
			return nil, tgerr.New(400, "USER_ALREADY_PARTICIPANT")
		}

		return nil, h.internal(ctx, "join channel", err)
	}

	if user.ID != actor.ID {
		h.pushUpdates(ctx, user.ID, h.channelUpdate(ctx, user.ID, p.channel.ID))
	}

	if !p.channel.Megagroup {
		return h.channelUpdate(ctx, actor.ID, p.channel.ID), nil
	}

	return h.channelService(ctx, actor, p.channel.ID, &tg.MessageActionChatAddUser{Users: []int64{user.ID}})
}

// channelsJoinChannel joins a public channel.
func (h *Handler) channelsJoinChannel(
	ctx context.Context, req *tg.ChannelsJoinChannelRequest,
) (tg.MessagesChatInviteJoinResultClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if p.isMember {
		return nil, tgerr.New(400, "USER_ALREADY_PARTICIPANT")
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	u, err := h.join(ctx, caller, p, caller)
	if err != nil {
		return nil, err
	}

	return &tg.MessagesChatInviteJoinResultOk{Updates: u}, nil
}

// channelsInviteToChannel adds users to a channel.
func (h *Handler) channelsInviteToChannel(ctx context.Context, req *tg.ChannelsInviteToChannelRequest) (*tg.MessagesInvitedUsers, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	// Members of a supergroup may invite; only admins to a broadcast channel.
	if !p.isMember || (!p.channel.Megagroup && p.member.Role == teled.RoleMember) {
		return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
	}

	users, err := h.inputUsers(ctx, caller, req.Users)
	if err != nil {
		return nil, err
	}

	res := &tg.MessagesInvitedUsers{Updates: h.channelUpdate(ctx, caller.ID, p.channel.ID)}

	for _, user := range users {
		u, err := h.join(ctx, caller, p, user)
		if err != nil {
			return nil, err
		}

		res.Updates = u
	}

	return res, nil
}

// channelsLeaveChannel leaves a channel; the creator cannot.
func (h *Handler) channelsLeaveChannel(ctx context.Context, in tg.InputChannelClass) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, in)
	if err != nil {
		return nil, err
	}

	if !p.isMember {
		return nil, tgerr.New(400, "USER_NOT_PARTICIPANT")
	}

	if p.member.Role == teled.RoleCreator {
		return nil, tgerr.New(400, "CHANNEL_CREATOR_LEAVE")
	}

	if p.channel.Megagroup {
		if _, err := h.channelService(ctx, caller, p.channel.ID, &tg.MessageActionChatDeleteUser{UserID: caller.ID}); err != nil {
			return nil, err
		}
	}

	if err := h.db.LeaveChannel(ctx, p.channel.ID, caller.ID); err != nil {
		return nil, h.internal(ctx, "leave channel", err)
	}

	return h.channelUpdate(ctx, caller.ID, p.channel.ID), nil
}

// channelsEditTitle renames a channel.
func (h *Handler) channelsEditTitle(ctx context.Context, req *tg.ChannelsEditTitleRequest) (tg.UpdatesClass, error) {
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

	title, err := validTitle(req.Title)
	if err != nil {
		return nil, err
	}

	if _, err := h.db.EditChannel(ctx, p.channel.ID, &title, nil, nil); err != nil {
		return nil, h.internal(ctx, "edit channel title", err)
	}

	return h.channelService(ctx, caller, p.channel.ID, &tg.MessageActionChatEditTitle{Title: title})
}

// messagesEditChatAbout changes the description of a channel.
func (h *Handler) messagesEditChatAbout(ctx context.Context, req *tg.MessagesEditChatAboutRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return false, err
	}

	if !p.isChannel {
		return false, tgerr.New(400, "PEER_ID_INVALID")
	}

	if err := p.admin(); err != nil {
		return false, err
	}

	if len([]rune(req.About)) > channelAboutMax {
		return false, tgerr.New(400, "CHAT_ABOUT_TOO_LONG")
	}

	if _, err := h.db.EditChannel(ctx, p.channel.ID, nil, &req.About, nil); err != nil {
		return false, h.internal(ctx, "edit channel about", err)
	}

	return true, nil
}

// channelUsername checks a username for a channel: free, or the channel's.
func (h *Handler) channelUsername(ctx context.Context, p peerRef, username string) error {
	if len([]rune(username)) < channelUsernameMinRunes || !validUsername(username) {
		return tgerr.New(400, "USERNAME_INVALID")
	}

	if _, taken, err := h.db.UserByUsername(ctx, username); err != nil {
		return h.internal(ctx, "username lookup", err)
	} else if taken {
		return tgerr.New(400, "USERNAME_OCCUPIED")
	}

	c, taken, err := h.db.ChannelByUsername(ctx, username)
	if err != nil {
		return h.internal(ctx, "username lookup", err)
	}

	if taken && c.ID != p.channel.ID {
		return tgerr.New(400, "USERNAME_OCCUPIED")
	}

	return nil
}

// channelsCheckUsername reports whether a channel may take a username.
func (h *Handler) channelsCheckUsername(ctx context.Context, req *tg.ChannelsCheckUsernameRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return false, err
	}

	if err := h.channelUsername(ctx, p, req.Username); err != nil {
		if tgerr.Is(err, "USERNAME_OCCUPIED") {
			return false, nil
		}

		return false, err
	}

	return true, nil
}

// channelsUpdateUsername makes a channel public under a username, or
// private with an empty one.
func (h *Handler) channelsUpdateUsername(ctx context.Context, req *tg.ChannelsUpdateUsernameRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return false, err
	}

	if p.member.Role != teled.RoleCreator || !p.isMember {
		return false, tgerr.New(400, "CHAT_ADMIN_REQUIRED")
	}

	if req.Username != "" {
		if err := h.channelUsername(ctx, p, req.Username); err != nil {
			return false, err
		}
	}

	if _, err := h.db.EditChannel(ctx, p.channel.ID, nil, nil, &req.Username); err != nil {
		return false, h.internal(ctx, "update channel username", err)
	}

	return true, nil
}

// tgParticipant converts a member as self sees them.
func tgParticipant(c teled.Channel, m teled.ChannelMember, self int64) tg.ChannelParticipantClass {
	switch {
	case m.Role == teled.RoleCreator:
		p := &tg.ChannelParticipantCreator{UserID: m.UserID, AdminRights: adminRights(c)}
		p.SetFlags()

		return p
	case m.Role == teled.RoleAdmin:
		p := &tg.ChannelParticipantAdmin{
			UserID: m.UserID, InviterID: m.InviterID, PromotedBy: c.CreatorID, Date: int(m.Date.Unix()),
			AdminRights: adminRights(c), Self: m.UserID == self,
		}
		p.SetFlags()

		return p
	case m.UserID == self:
		p := &tg.ChannelParticipantSelf{UserID: m.UserID, InviterID: m.InviterID, Date: int(m.Date.Unix())}
		p.SetFlags()

		return p
	default:
		p := &tg.ChannelParticipant{UserID: m.UserID, Date: int(m.Date.Unix())}
		p.SetFlags()

		return p
	}
}

// channelsGetParticipants lists the members of a channel.
func (h *Handler) channelsGetParticipants(
	ctx context.Context, req *tg.ChannelsGetParticipantsRequest,
) (tg.ChannelsChannelParticipantsClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if !p.channel.Megagroup && (!p.isMember || p.member.Role == teled.RoleMember) {
		return nil, tgerr.New(400, "CHAT_ADMIN_REQUIRED")
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > channelParticipantsMax {
		limit = channelParticipantsMax
	}

	members, err := h.db.ChannelMembers(ctx, p.channel.ID, req.Offset, limit)
	if err != nil {
		return nil, h.internal(ctx, "channel members", err)
	}

	_, admins := req.Filter.(*tg.ChannelParticipantsAdmins)
	out := &tg.ChannelsChannelParticipants{Count: p.channel.Members}
	e := newEntities()

	for _, m := range members {
		if admins && m.Role == teled.RoleMember {
			continue
		}

		out.Participants = append(out.Participants, tgParticipant(p.channel, m, caller.ID))
		e.user(m.UserID)
	}

	if out.Users, out.Chats, err = h.resolve(ctx, caller.ID, e); err != nil {
		return nil, h.internal(ctx, "participants entities", err)
	}

	return out, nil
}

// channelsGetParticipant returns one member of a channel.
func (h *Handler) channelsGetParticipant(
	ctx context.Context, req *tg.ChannelsGetParticipantRequest,
) (*tg.ChannelsChannelParticipant, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	user, err := h.resolvePeerUser(ctx, caller, req.Participant)
	if err != nil {
		return nil, err
	}

	m, ok, err := h.db.ChannelMember(ctx, p.channel.ID, user.ID)
	if err != nil {
		return nil, h.internal(ctx, "channel member", err)
	}

	if !ok {
		return nil, tgerr.New(400, "USER_NOT_PARTICIPANT")
	}

	e := newEntities()
	e.user(user.ID)

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "participant entities", err)
	}

	return &tg.ChannelsChannelParticipant{Participant: tgParticipant(p.channel, m, caller.ID), Users: users, Chats: chats}, nil
}

// channelMessages converts channel messages with their entities.
func (h *Handler) channelMessages(ctx context.Context, self int64, p peerRef, msgs []teled.Message) (*tg.MessagesChannelMessages, error) {
	h.discussions(ctx, self, msgs)

	res, err := h.messagesOf(ctx, self, p.key, msgs)
	if err != nil {
		return nil, err
	}

	return &tg.MessagesChannelMessages{
		Pts: p.channel.Pts, Count: int(p.channel.TopMessageID),
		Messages: res.Messages, Users: res.Users, Chats: res.Chats,
	}, nil
}

// channelsGetMessages returns messages of a channel by id.
func (h *Handler) channelsGetMessages(ctx context.Context, req *tg.ChannelsGetMessagesRequest) (tg.MessagesMessagesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	var ids []int64

	for _, in := range req.ID {
		if id, ok := in.(*tg.InputMessageID); ok {
			ids = append(ids, int64(id.ID))
		}
	}

	msgs, err := h.db.ChannelMessages(ctx, caller.ID, p.channel.ID, ids)
	if err != nil {
		return nil, h.internal(ctx, "channel messages", err)
	}

	return h.channelMessages(ctx, caller.ID, p, msgs)
}

// channelsReadHistory marks a channel read.
func (h *Handler) channelsReadHistory(ctx context.Context, req *tg.ChannelsReadHistoryRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return false, err
	}

	if !p.isMember {
		return false, tgerr.New(400, "CHANNEL_PRIVATE")
	}

	res, err := h.db.ReadChannel(ctx, p.channel.ID, caller.ID, int64(req.MaxID))
	if err != nil {
		return false, h.internal(ctx, "read channel", err)
	}

	now := int(time.Now().Unix())
	e := newEntities()
	e.peer(p.key)

	inbox := &tg.UpdateReadChannelInbox{
		ChannelID: p.channel.ID, MaxID: int(res.MaxID), StillUnreadCount: res.UnreadCount, Pts: p.channel.Pts,
	}
	inbox.SetFlags()
	h.pushWith(ctx, caller.ID, now, e, inbox)

	for _, rc := range res.Receipts {
		e := newEntities()
		e.peer(p.key)
		h.pushWith(ctx, rc.UserID, now, e, &tg.UpdateReadChannelOutbox{ChannelID: p.channel.ID, MaxID: int(rc.MaxID)})
	}

	return true, nil
}

// channelsDeleteMessages deletes messages of a channel: their own, or any
// for an admin.
func (h *Handler) channelsDeleteMessages(ctx context.Context, req *tg.ChannelsDeleteMessagesRequest) (*tg.MessagesAffectedMessages, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if !p.isMember {
		return nil, tgerr.New(403, "MESSAGE_DELETE_FORBIDDEN")
	}

	ids := make([]int64, 0, len(req.ID))
	for _, id := range req.ID {
		ids = append(ids, int64(id))
	}

	if p.member.Role == teled.RoleMember {
		msgs, err := h.db.ChannelMessages(ctx, caller.ID, p.channel.ID, ids)
		if err != nil {
			return nil, h.internal(ctx, "channel messages", err)
		}

		for _, m := range msgs {
			if m.FromUserID != caller.ID {
				return nil, tgerr.New(403, "MESSAGE_DELETE_FORBIDDEN")
			}
		}
	}

	c, err := h.db.DeleteChannelMessages(ctx, p.channel.ID, ids)
	if err != nil {
		return nil, h.internal(ctx, "delete channel messages", err)
	}

	if c.PtsCount > 0 {
		upd := &tg.UpdateDeleteChannelMessages{
			ChannelID: p.channel.ID, Messages: int64sToInts(c.IDs), Pts: c.Pts, PtsCount: c.PtsCount,
		}
		h.pushChannel(ctx, p.channel.ID, 0, func(userID int64) (*tg.Updates, bool) {
			return &tg.Updates{Updates: []tg.UpdateClass{upd}, Date: int(time.Now().Unix())}, true
		})
	}

	return &tg.MessagesAffectedMessages{Pts: c.Pts, PtsCount: c.PtsCount}, nil
}

// editChannelMessage edits a channel message: the author's, or a post for
// an admin.
func (h *Handler) editChannelMessage(
	ctx context.Context, caller teled.User, p peerRef, id int64, edit teled.MessageEdit,
) (tg.UpdatesClass, error) {
	m, ok := h.channelMessage(ctx, caller.ID, p.channel.ID, id)
	if !ok {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	if m.FromUserID != caller.ID && (!m.Post || p.admin() != nil) {
		return nil, tgerr.New(403, "MESSAGE_AUTHOR_REQUIRED")
	}

	c, err := h.db.EditChannelMessage(ctx, p.channel.ID, id, edit)
	if err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "edit channel message", err)
	}

	date := int(time.Now().Unix())
	update := func(userID int64) (*tg.Updates, bool) {
		m, ok := h.channelMessage(ctx, userID, p.channel.ID, id)
		if !ok {
			return nil, false
		}

		u, err := h.updatesFor(ctx, userID, date, []teled.Message{m},
			&tg.UpdateEditChannelMessage{Message: messageOf(m), Pts: c.Pts, PtsCount: c.PtsCount})

		return u, err == nil
	}

	h.pushChannel(ctx, p.channel.ID, caller.ID, update)

	u, ok := update(caller.ID)
	if !ok {
		return nil, h.internal(ctx, "edited channel message", errors.New("no message"))
	}

	return u, nil
}

// pinChannelMessage pins or unpins a message for every member.
func (h *Handler) pinChannelMessage(ctx context.Context, caller teled.User, p peerRef, id int64, pinned bool) (tg.UpdatesClass, error) {
	if !p.isMember || (!p.channel.Megagroup && p.member.Role == teled.RoleMember) {
		return nil, tgerr.New(400, "CHAT_ADMIN_REQUIRED")
	}

	c, err := h.db.PinChannelMessage(ctx, p.channel.ID, id, pinned)
	if err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "pin channel message", err)
	}

	now := int(time.Now().Unix())
	upd := &tg.UpdatePinnedChannelMessages{
		Pinned: pinned, ChannelID: p.channel.ID, Messages: int64sToInts(c.IDs), Pts: c.Pts, PtsCount: c.PtsCount,
	}
	upd.SetFlags()

	h.pushChannel(ctx, p.channel.ID, caller.ID, func(int64) (*tg.Updates, bool) {
		return &tg.Updates{Updates: []tg.UpdateClass{upd}, Date: now}, true
	})

	return h.channelUpdateWith(ctx, caller.ID, p, now, upd), nil
}

// channelUpdateWith wraps updates with the channel entity.
func (h *Handler) channelUpdateWith(ctx context.Context, userID int64, p peerRef, date int, updates ...tg.UpdateClass) *tg.Updates {
	e := newEntities()
	e.peer(p.key)

	users, chats, err := h.resolve(ctx, userID, e)
	if err != nil {
		log.For(h.lg).Error(ctx, "channel entities", log.Error(err))
	}

	return &tg.Updates{Updates: updates, Users: users, Chats: chats, Date: date}
}

// reactChannel sets the caller's reaction to a channel message and pushes
// the new reactions to every member.
func (h *Handler) reactChannel(ctx context.Context, caller teled.User, p peerRef, id int64, emoji string) (tg.UpdatesClass, error) {
	if !p.isMember {
		return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
	}

	if err := h.db.SetChannelReaction(ctx, p.channel.ID, id, caller.ID, emoji); err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "channel reaction", err)
	}

	now := int(time.Now().Unix())
	update := func(userID int64) (*tg.Updates, bool) {
		m, ok := h.channelMessage(ctx, userID, p.channel.ID, id)
		if !ok {
			return nil, false
		}

		return h.channelUpdateWith(ctx, userID, p, now, reactionsUpdate(m)), true
	}

	h.pushChannel(ctx, p.channel.ID, caller.ID, update)

	u, ok := update(caller.ID)
	if !ok {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	return u, nil
}

// typingChannel relays typing in a supergroup to the other members.
func (h *Handler) typingChannel(ctx context.Context, caller teled.User, p peerRef, action tg.SendMessageActionClass) error {
	if err := p.writable(); err != nil {
		return err
	}

	now := int(time.Now().Unix())

	h.pushChannel(ctx, p.channel.ID, caller.ID, func(userID int64) (*tg.Updates, bool) {
		e := newEntities()
		e.user(caller.ID)
		e.peer(p.key)

		users, chats, err := h.resolve(ctx, userID, e)
		if err != nil {
			return nil, false
		}

		return &tg.Updates{
			Updates: []tg.UpdateClass{&tg.UpdateChannelUserTyping{
				ChannelID: p.channel.ID, FromID: &tg.PeerUser{UserID: caller.ID}, Action: action,
			}},
			Users: users, Chats: chats, Date: now,
		}, true
	})

	return nil
}

// updatesGetChannelDifference returns the channel's updates after a pts.
func (h *Handler) updatesGetChannelDifference(
	ctx context.Context, req *tg.UpdatesGetChannelDifferenceRequest,
) (tg.UpdatesChannelDifferenceClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	p, err := h.inputChannel(ctx, caller, req.Channel)
	if err != nil {
		return nil, err
	}

	if err := p.readable(); err != nil {
		return nil, err
	}

	limit := req.Limit
	if limit <= 0 || limit > channelDifferenceLimit {
		limit = channelDifferenceLimit
	}

	entries, pts, err := h.db.ChannelDifference(ctx, p.channel.ID, req.Pts, limit+1)
	if err != nil {
		return nil, h.internal(ctx, "channel difference", err)
	}

	if len(entries) == 0 {
		empty := &tg.UpdatesChannelDifferenceEmpty{Final: true, Pts: pts, Timeout: channelDifferenceWait}
		empty.SetFlags()

		return empty, nil
	}

	final := len(entries) <= limit
	if !final {
		entries = entries[:limit]
		pts = entries[len(entries)-1].Pts
	}

	diff := &tg.UpdatesChannelDifference{Final: final, Pts: pts, Timeout: channelDifferenceWait}
	e := newEntities()
	e.peer(p.key)

	for _, en := range entries {
		ids := teled.DecodeDeleted(en.Extra)

		switch en.Type {
		case teled.UpdateNew, teled.UpdateEdit:
			msgs, err := h.db.ChannelMessages(ctx, caller.ID, p.channel.ID, ids)
			if err != nil {
				return nil, h.internal(ctx, "channel difference messages", err)
			}

			h.discussions(ctx, caller.ID, msgs)

			for _, m := range msgs {
				e.message(m)

				if en.Type == teled.UpdateNew {
					diff.NewMessages = append(diff.NewMessages, messageOf(m))
				} else {
					diff.OtherUpdates = append(diff.OtherUpdates, &tg.UpdateEditChannelMessage{
						Message: messageOf(m), Pts: en.Pts, PtsCount: en.PtsCount,
					})
				}
			}
		case teled.UpdateDelete:
			diff.OtherUpdates = append(diff.OtherUpdates, &tg.UpdateDeleteChannelMessages{
				ChannelID: p.channel.ID, Messages: int64sToInts(ids), Pts: en.Pts, PtsCount: en.PtsCount,
			})
		case teled.UpdatePin:
			_, pinnedIDs, pinned := teled.DecodePinned(en.Extra)
			u := &tg.UpdatePinnedChannelMessages{
				Pinned: pinned, ChannelID: p.channel.ID, Messages: int64sToInts(pinnedIDs), Pts: en.Pts, PtsCount: en.PtsCount,
			}
			u.SetFlags()
			diff.OtherUpdates = append(diff.OtherUpdates, u)
		}
	}

	if diff.Users, diff.Chats, err = h.resolve(ctx, caller.ID, e); err != nil {
		return nil, h.internal(ctx, "channel difference entities", err)
	}

	diff.SetFlags()

	return diff, nil
}

// channelDialogs returns the caller's channels in a folder (or any, with
// AllFolders) as dialogs with their top messages and dates.
func (h *Handler) channelDialogs(
	ctx context.Context, self int64, folder int, folders map[int64]int, e *entities,
) ([]datedDialog, error) {
	dialogs, err := h.db.ChannelDialogs(ctx, self)
	if err != nil {
		return nil, err
	}

	var out []datedDialog

	for _, d := range dialogs {
		key := teled.ChannelPeer(d.Channel.ID)
		if folder != teled.AllFolders && folders[key] != folder {
			continue
		}

		dl := &tg.Dialog{
			Peer:            &tg.PeerChannel{ChannelID: d.Channel.ID},
			TopMessage:      int(d.TopMessageID),
			ReadInboxMaxID:  int(d.Member.ReadInboxMaxID),
			ReadOutboxMaxID: int(d.Member.ReadOutboxMaxID),
			UnreadCount:     d.UnreadCount,
			FolderID:        folders[key],
			Pts:             d.Channel.Pts,
		}

		e.peer(key)

		dd := datedDialog{key: key, dialog: dl, date: d.TopDate}

		if d.TopMessageID != 0 {
			if m, ok := h.channelMessage(ctx, self, d.Channel.ID, d.TopMessageID); ok {
				dd.top = &m
				e.message(m)
			}
		}

		out = append(out, dd)
	}

	return out, nil
}

// datedDialog is a dialog with the date of its top message, for ordering.
type datedDialog struct {
	key    int64
	dialog *tg.Dialog
	top    *teled.Message
	date   time.Time
}

// validUsername reports whether s is a valid public username: letters,
// digits and underscores, starting with a letter.
func validUsername(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}

	for i, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z':
		case i > 0 && (r >= '0' && r <= '9' || r == '_'):
		default:
			return false
		}
	}

	return !strings.HasSuffix(s, "_")
}

// sortDialogs orders dialogs by the date of their top message, newest first.
func sortDialogs(d []datedDialog) {
	slices.SortStableFunc(d, func(a, b datedDialog) int { return b.date.Compare(a.date) })
}

// resolveChannelUsername resolves the username of a public channel.
func (h *Handler) resolveChannelUsername(ctx context.Context, username string) (*tg.ContactsResolvedPeer, error) {
	c, ok, err := h.db.ChannelByUsername(ctx, username)
	if err != nil {
		return nil, h.internal(ctx, "resolve channel username", err)
	}

	if !ok {
		return nil, tgerr.New(400, "USERNAME_NOT_OCCUPIED")
	}

	var self int64
	if caller, err := h.requireCaller(ctx); err == nil {
		self = caller.ID
	}

	e := newEntities()
	e.peer(teled.ChannelPeer(c.ID))

	users, chats, err := h.resolve(ctx, self, e)
	if err != nil {
		return nil, h.internal(ctx, "resolve channel entities", err)
	}

	return &tg.ContactsResolvedPeer{Peer: &tg.PeerChannel{ChannelID: c.ID}, Users: users, Chats: chats}, nil
}
