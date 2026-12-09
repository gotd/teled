package rpc

import (
	"context"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// chatTitleMax is the longest title of a group, as in Telegram.
const chatTitleMax = 128

// peerRef is a resolved conversation: a private chat, a basic group or a
// channel.
type peerRef struct {
	key    int64 // peer key
	user   teled.User
	chat   teled.Chat
	isChat bool

	channel   teled.Channel
	member    teled.ChannelMember // the caller's membership, when isMember
	isChannel bool
	isMember  bool
}

// resolvePeer resolves a private chat, a basic group or a channel.
func (h *Handler) resolvePeer(ctx context.Context, caller teled.User, in tg.InputPeerClass) (peerRef, error) {
	if c, ok := in.(*tg.InputPeerChannel); ok {
		return h.channelRef(ctx, caller, c.ChannelID, c.AccessHash)
	}

	if c, ok := in.(*tg.InputPeerChat); ok {
		chat, err := h.chat(ctx, c.ChatID)
		if err != nil {
			return peerRef{}, err
		}

		return peerRef{key: teled.ChatPeer(chat.ID), chat: chat, isChat: true}, nil
	}

	u, err := h.resolvePeerUser(ctx, caller, in)
	if err != nil {
		return peerRef{}, err
	}

	return peerRef{key: u.ID, user: u}, nil
}

// chat returns a group or CHAT_ID_INVALID.
func (h *Handler) chat(ctx context.Context, id int64) (teled.Chat, error) {
	chat, ok, err := h.db.ChatByID(ctx, id)
	if err != nil {
		return teled.Chat{}, h.internal(ctx, "lookup chat", err)
	}

	if !ok {
		return teled.Chat{}, tgerr.New(400, "CHAT_ID_INVALID")
	}

	return chat, nil
}

// memberChat returns a group the caller is a member of.
func (h *Handler) memberChat(ctx context.Context, caller teled.User, id int64) (teled.Chat, error) {
	chat, err := h.chat(ctx, id)
	if err != nil {
		return teled.Chat{}, err
	}

	if !chat.Member(caller.ID) {
		return teled.Chat{}, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
	}

	return chat, nil
}

// tgPeer converts a peer key.
func tgPeer(key int64) tg.PeerClass {
	if channelID, ok := teled.PeerChannel(key); ok {
		return &tg.PeerChannel{ChannelID: channelID}
	}

	if chatID, ok := teled.PeerChat(key); ok {
		return &tg.PeerChat{ChatID: chatID}
	}

	return &tg.PeerUser{UserID: key}
}

// tgChat converts a group as self sees it: a group self left or was removed
// from is forbidden.
func tgChat(c teled.Chat, self int64) tg.ChatClass {
	if !c.Member(self) {
		return &tg.ChatForbidden{ID: c.ID, Title: c.Title}
	}

	ch := &tg.Chat{
		ID:                c.ID,
		Title:             c.Title,
		Photo:             &tg.ChatPhotoEmpty{},
		ParticipantsCount: len(c.Members),
		Date:              int(c.Date.Unix()),
		Version:           c.Version,
		Creator:           c.CreatorID == self,
	}
	ch.SetFlags()

	return ch
}

// chatParticipants converts the members of a group.
func chatParticipants(c teled.Chat) *tg.ChatParticipants {
	p := &tg.ChatParticipants{ChatID: c.ID, Version: c.Version}

	for _, m := range c.Members {
		if m.UserID == c.CreatorID {
			p.Participants = append(p.Participants, &tg.ChatParticipantCreator{UserID: m.UserID})

			continue
		}

		p.Participants = append(p.Participants, &tg.ChatParticipant{
			UserID: m.UserID, InviterID: m.InviterID, Date: int(m.Date.Unix()),
		})
	}

	return p
}

// encodeAction TL-encodes the action of a service message.
func encodeAction(a tg.MessageActionClass) []byte {
	var b bin.Buffer
	if err := a.Encode(&b); err != nil {
		return nil
	}

	return b.Raw()
}

// decodeAction is the inverse of encodeAction; nil when data is not one.
func decodeAction(data []byte) tg.MessageActionClass {
	if len(data) == 0 {
		return nil
	}

	a, err := tg.DecodeMessageAction(&bin.Buffer{Buf: data})
	if err != nil {
		return nil
	}

	return a
}

// actionUsers returns the users a service action mentions.
func actionUsers(a tg.MessageActionClass) []int64 {
	switch a := a.(type) {
	case *tg.MessageActionChatCreate:
		return a.Users
	case *tg.MessageActionChatAddUser:
		return a.Users
	case *tg.MessageActionChatDeleteUser:
		return []int64{a.UserID}
	default:
		return nil
	}
}

// messageOf converts a stored message: a service message or a regular one.
func messageOf(m teled.Message) tg.MessageClass {
	if a := decodeAction(m.Action); a != nil {
		s := &tg.MessageService{
			ID:     int(m.LocalID),
			Out:    m.Out,
			Post:   m.Post,
			PeerID: tgPeer(m.Peer),
			Date:   int(m.Date.Unix()),
			Action: a,
		}

		s.FromID = fromPeer(m)

		if reply := replyHeader(m); reply != nil {
			s.ReplyTo = reply
		}

		s.SetFlags()

		return s
	}

	return dmMessage(m)
}

// entities collects the users and groups a response mentions.
type entities struct {
	users    map[int64]struct{}
	chats    map[int64]struct{}
	channels map[int64]struct{}
}

func newEntities() *entities {
	return &entities{users: map[int64]struct{}{}, chats: map[int64]struct{}{}, channels: map[int64]struct{}{}}
}

func (e *entities) user(ids ...int64) {
	for _, id := range ids {
		if id != 0 {
			e.users[id] = struct{}{}
		}
	}
}

func (e *entities) peer(key int64) {
	if channelID, ok := teled.PeerChannel(key); ok {
		e.channels[channelID] = struct{}{}

		return
	}

	if chatID, ok := teled.PeerChat(key); ok {
		e.chats[chatID] = struct{}{}

		return
	}

	e.user(key)
}

func (e *entities) message(m teled.Message) {
	e.user(m.FromUserID, m.FwdFromUserID)
	e.peer(m.Peer)

	if m.FwdFromChannelID != 0 {
		e.peer(teled.ChannelPeer(m.FwdFromChannelID))
	}

	if m.Replies != nil {
		e.peer(teled.ChannelPeer(m.Replies.GroupID))
	}

	if m.Poll != nil && m.Poll.PublicVoters {
		for _, v := range m.Poll.Votes {
			e.user(v.UserID)
		}
	}

	e.user(actionUsers(decodeAction(m.Action))...)
}

// resolve loads the collected users and groups as self sees them.
func (h *Handler) resolve(ctx context.Context, self int64, e *entities) ([]tg.UserClass, []tg.ChatClass, error) {
	e.user(self)

	userIDs := make([]int64, 0, len(e.users))
	for id := range e.users {
		userIDs = append(userIDs, id)
	}

	slices.Sort(userIDs)

	users, err := h.db.UsersByIDs(ctx, userIDs)
	if err != nil {
		return nil, nil, err
	}

	outUsers := make([]tg.UserClass, 0, len(users))
	for _, u := range users {
		outUsers = append(outUsers, h.tgUser(u, u.ID == self))
	}

	chatIDs := make([]int64, 0, len(e.chats))
	for id := range e.chats {
		chatIDs = append(chatIDs, id)
	}

	slices.Sort(chatIDs)

	chats, err := h.db.ChatsByIDs(ctx, chatIDs)
	if err != nil {
		return nil, nil, err
	}

	outChats := make([]tg.ChatClass, 0, len(chats))
	for _, c := range chats {
		outChats = append(outChats, tgChat(c, self))
	}

	channelIDs := make([]int64, 0, len(e.channels))
	for id := range e.channels {
		channelIDs = append(channelIDs, id)
	}

	slices.Sort(channelIDs)

	channels, err := h.db.ChannelsByIDs(ctx, channelIDs)
	if err != nil {
		return nil, nil, err
	}

	for _, c := range channels {
		m, ok, err := h.db.ChannelMember(ctx, c.ID, self)
		if err != nil {
			return nil, nil, err
		}

		outChats = append(outChats, tgChannel(c, m, ok))
	}

	return outUsers, outChats, nil
}

// updatesFor builds an updates container for self with the entities of msgs.
func (h *Handler) updatesFor(
	ctx context.Context, self int64, date int, msgs []teled.Message, updates ...tg.UpdateClass,
) (*tg.Updates, error) {
	e := newEntities()
	for _, m := range msgs {
		e.message(m)
	}

	users, chats, err := h.resolve(ctx, self, e)
	if err != nil {
		return nil, err
	}

	return &tg.Updates{Updates: updates, Users: users, Chats: chats, Date: date}, nil
}

// sendService sends a service message from caller to a group, delivers it
// to the members and returns the caller's updates.
func (h *Handler) sendService(ctx context.Context, caller teled.User, chatID int64, action tg.MessageActionClass) (*tg.Updates, error) {
	sent, err := h.db.SendMessage(ctx, teled.Outgoing{
		FromID:   caller.ID,
		PeerID:   teled.ChatPeer(chatID),
		RandomID: rand.Int64(), //nolint:gosec // not a secret
		Action:   encodeAction(action),
	})
	if err != nil {
		if errors.Is(err, teled.ErrChatID) {
			return nil, tgerr.New(403, "CHAT_WRITE_FORBIDDEN")
		}

		return nil, h.internal(ctx, "send service message", err)
	}

	h.deliver(ctx, sent)

	m, ok, err := h.db.MessageByGlobal(ctx, caller.ID, sent.GlobalID)
	if err != nil || !ok {
		return nil, h.internal(ctx, "service message", errors.Join(err, errors.New("no copy")))
	}

	u, err := h.updatesFor(ctx, caller.ID, int(sent.Date.Unix()), []teled.Message{m},
		&tg.UpdateNewMessage{Message: messageOf(m), Pts: sent.SenderPts, PtsCount: 1},
	)
	if err != nil {
		return nil, h.internal(ctx, "service entities", err)
	}

	return u, nil
}

// inputUsers resolves the users to invite to a group.
func (h *Handler) inputUsers(ctx context.Context, caller teled.User, in []tg.InputUserClass) ([]teled.User, error) {
	out := make([]teled.User, 0, len(in))

	for _, iu := range in {
		var peer tg.InputPeerClass

		switch u := iu.(type) {
		case *tg.InputUserSelf:
			peer = &tg.InputPeerSelf{}
		case *tg.InputUser:
			peer = &tg.InputPeerUser{UserID: u.UserID, AccessHash: u.AccessHash}
		default:
			return nil, tgerr.New(400, "USER_ID_INVALID")
		}

		user, err := h.resolvePeerUser(ctx, caller, peer)
		if err != nil {
			return nil, tgerr.New(400, "USER_ID_INVALID")
		}

		out = append(out, user)
	}

	return out, nil
}

// validTitle trims a group title, or fails with CHAT_TITLE_EMPTY.
func validTitle(title string) (string, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return "", tgerr.New(400, "CHAT_TITLE_EMPTY")
	}

	if r := []rune(title); len(r) > chatTitleMax {
		title = string(r[:chatTitleMax])
	}

	return title, nil
}

// messagesCreateChat creates a basic group with the caller and users.
func (h *Handler) messagesCreateChat(ctx context.Context, req *tg.MessagesCreateChatRequest) (*tg.MessagesInvitedUsers, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	title, err := validTitle(req.Title)
	if err != nil {
		return nil, err
	}

	users, err := h.inputUsers(ctx, caller, req.Users)
	if err != nil {
		return nil, err
	}

	ids := make([]int64, 0, len(users))
	for _, u := range users {
		if u.ID != caller.ID {
			ids = append(ids, u.ID)
		}
	}

	chat, err := h.db.CreateChat(ctx, caller.ID, title, ids)
	if err != nil {
		return nil, h.internal(ctx, "create chat", err)
	}

	u, err := h.sendService(ctx, caller, chat.ID, &tg.MessageActionChatCreate{Title: title, Users: append([]int64{caller.ID}, ids...)})
	if err != nil {
		return nil, err
	}

	return &tg.MessagesInvitedUsers{Updates: u}, nil
}

// messagesGetChats returns the groups among ids.
func (h *Handler) messagesGetChats(ctx context.Context, ids []int64) (tg.MessagesChatsClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	chats, err := h.db.ChatsByIDs(ctx, ids)
	if err != nil {
		return nil, h.internal(ctx, "get chats", err)
	}

	out := make([]tg.ChatClass, 0, len(chats))
	for _, c := range chats {
		out = append(out, tgChat(c, caller.ID))
	}

	return &tg.MessagesChats{Chats: out}, nil
}

// messagesGetFullChat returns a group with its members.
func (h *Handler) messagesGetFullChat(ctx context.Context, chatID int64) (*tg.MessagesChatFull, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	chat, err := h.chat(ctx, chatID)
	if err != nil {
		return nil, err
	}

	full := &tg.ChatFull{
		ID:             chat.ID,
		NotifySettings: tg.PeerNotifySettings{},
	}

	if chat.Member(caller.ID) {
		full.Participants = chatParticipants(chat)
	} else {
		full.Participants = &tg.ChatParticipantsForbidden{ChatID: chat.ID}
	}

	if folders, err := h.db.DialogFolders(ctx, caller.ID); err == nil {
		full.FolderID = folders[teled.ChatPeer(chat.ID)]
	}

	full.SetFlags()

	e := newEntities()
	e.peer(teled.ChatPeer(chat.ID))

	for _, m := range chat.Members {
		e.user(m.UserID)
	}

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "full chat entities", err)
	}

	return &tg.MessagesChatFull{FullChat: full, Chats: chats, Users: users}, nil
}

// messagesAddChatUser adds a user to a group.
func (h *Handler) messagesAddChatUser(ctx context.Context, req *tg.MessagesAddChatUserRequest) (*tg.MessagesInvitedUsers, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	if _, err := h.memberChat(ctx, caller, req.ChatID); err != nil {
		return nil, err
	}

	users, err := h.inputUsers(ctx, caller, []tg.InputUserClass{req.UserID})
	if err != nil {
		return nil, err
	}

	user := users[0]
	if _, err := h.db.AddChatMember(ctx, req.ChatID, user.ID, caller.ID); err != nil {
		if errors.Is(err, teled.ErrChatMember) {
			return nil, tgerr.New(400, "USER_ALREADY_PARTICIPANT")
		}

		return nil, h.internal(ctx, "add chat member", err)
	}

	u, err := h.sendService(ctx, caller, req.ChatID, &tg.MessageActionChatAddUser{Users: []int64{user.ID}})
	if err != nil {
		return nil, err
	}

	return &tg.MessagesInvitedUsers{Updates: u}, nil
}

// messagesDeleteChatUser removes a user from a group, or the caller leaves
// it. Only the creator or the inviter may remove others.
func (h *Handler) messagesDeleteChatUser(ctx context.Context, req *tg.MessagesDeleteChatUserRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	chat, err := h.memberChat(ctx, caller, req.ChatID)
	if err != nil {
		return nil, err
	}

	users, err := h.inputUsers(ctx, caller, []tg.InputUserClass{req.UserID})
	if err != nil {
		return nil, err
	}

	user := users[0]

	i := slices.IndexFunc(chat.Members, func(m teled.ChatMember) bool { return m.UserID == user.ID })
	if i < 0 {
		return nil, tgerr.New(400, "USER_NOT_PARTICIPANT")
	}

	if user.ID != caller.ID && caller.ID != chat.CreatorID && chat.Members[i].InviterID != caller.ID {
		return nil, tgerr.New(403, "CHAT_ADMIN_REQUIRED")
	}

	// The service message reaches the removed user too.
	u, err := h.sendService(ctx, caller, req.ChatID, &tg.MessageActionChatDeleteUser{UserID: user.ID})
	if err != nil {
		return nil, err
	}

	chat, err = h.db.RemoveChatMember(ctx, req.ChatID, user.ID)
	if err != nil {
		return nil, h.internal(ctx, "remove chat member", err)
	}

	// The caller sees the group as it is now.
	for i, c := range u.Chats {
		if c.GetID() == chat.ID {
			u.Chats[i] = tgChat(chat, caller.ID)
		}
	}

	return u, nil
}

// messagesEditChatTitle renames a group.
func (h *Handler) messagesEditChatTitle(ctx context.Context, req *tg.MessagesEditChatTitleRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	if _, err := h.memberChat(ctx, caller, req.ChatID); err != nil {
		return nil, err
	}

	title, err := validTitle(req.Title)
	if err != nil {
		return nil, err
	}

	if _, err := h.db.EditChatTitle(ctx, req.ChatID, title); err != nil {
		return nil, h.internal(ctx, "edit chat title", err)
	}

	return h.sendService(ctx, caller, req.ChatID, &tg.MessageActionChatEditTitle{Title: title})
}
