package rpc

import (
	"context"
	"time"

	"github.com/go-faster/errors"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// onlineWindow bounds how long after a user's last activity they are still
// reported as online.
const onlineWindow = time.Minute

// userStatus returns real presence for a user. UserStatusEmpty renders in
// clients as "last seen a long time ago"; instead the caller (self) and any user
// active within onlineWindow are reported online, a user seen earlier is
// reported offline with that timestamp, and a user never seen this process is
// reported as "recently".
func (h *Handler) userStatus(userID int64, self bool) tg.UserStatusClass {
	now := time.Now()
	if self {
		return &tg.UserStatusOnline{Expires: int(now.Add(onlineWindow).Unix())}
	}

	ts, ok := h.sessions.lastSeenAt(userID)
	switch {
	case !ok:
		return &tg.UserStatusRecently{}
	case now.Sub(ts) < onlineWindow:
		return &tg.UserStatusOnline{Expires: int(ts.Add(onlineWindow).Unix())}
	default:
		return &tg.UserStatusOffline{WasOnline: int(ts.Unix())}
	}
}

// tgUser maps a stored user to its tg.User wire form, including real presence.
func (h *Handler) tgUser(u teled.User, self bool) *tg.User {
	user := &tg.User{
		ID:         u.ID,
		AccessHash: u.AccessHash,
		FirstName:  u.FirstName,
		LastName:   u.LastName,
		Self:       self,
		Photo:      &tg.UserProfilePhotoEmpty{},
		Status:     h.userStatus(u.ID, self),
	}
	if u.Username != "" {
		user.Username = u.Username
	}

	if u.Phone != "" {
		user.Phone = u.Phone
	}

	if u.IsBot {
		user.Bot = true
		user.BotInfoVersion = 1
	}

	user.SetFlags()

	return user
}

// effectiveKeyID resolves a request's auth key to the key that holds the
// authorization. A temporary (PFS) key bound via auth.bindTempAuthKey maps to
// its permanent key; any other key passes through unchanged.
func (h *Handler) effectiveKeyID(ctx context.Context, keyID [8]byte) ([8]byte, error) {
	if h.db == nil {
		return keyID, nil
	}

	perm, ok, err := h.db.PermAuthKey(ctx, keyID)
	if err != nil {
		return keyID, err
	}

	if ok {
		return perm, nil
	}

	return keyID, nil
}

// callerUser resolves the user logged in on the requesting session, if any.
func (h *Handler) callerUser(ctx context.Context) (teled.User, bool, error) {
	keyID, ok := callerKeyID(ctx)
	if !ok || h.db == nil {
		return teled.User{}, false, nil
	}

	keyID, err := h.effectiveKeyID(ctx, keyID)
	if err != nil {
		return teled.User{}, false, err
	}

	userID, ok, err := h.db.SessionUserID(ctx, keyID)
	if err != nil || !ok {
		return teled.User{}, false, err
	}

	u, ok, err := h.db.UserByID(ctx, userID)
	if err != nil || !ok {
		return teled.User{}, false, err
	}

	return *u, true, nil
}

// resolvePeerUser resolves an InputPeer to a stored user (DMs only).
func (h *Handler) resolvePeerUser(ctx context.Context, caller teled.User, peer tg.InputPeerClass) (teled.User, error) {
	switch p := peer.(type) {
	case *tg.InputPeerSelf:
		return caller, nil
	case *tg.InputPeerUser:
		u, ok, err := h.db.UserByID(ctx, p.UserID)
		if err != nil {
			return teled.User{}, h.internal(ctx, "lookup peer", err)
		}

		if !ok || u.AccessHash != p.AccessHash {
			return teled.User{}, tgerr.New(400, "PEER_ID_INVALID")
		}

		return *u, nil
	default:
		return teled.User{}, tgerr.New(400, "PEER_ID_INVALID")
	}
}

// replyHeader is the reply header of a message: the message it replies to
// and, in a forum, its topic; nil for neither.
func replyHeader(m teled.Message) *tg.MessageReplyHeader {
	topic := m.TopicID
	if topic == m.LocalID {
		topic = 0 // the topicCreate message starts the topic
	}

	if m.ReplyToLocalID == 0 && topic == 0 {
		return nil
	}

	r := &tg.MessageReplyHeader{ReplyToMsgID: int(m.ReplyToLocalID), ForumTopic: m.Forum && topic != 0}

	switch {
	case topic == 0:
	case m.ReplyToLocalID == 0 || m.ReplyToLocalID == topic:
		r.ReplyToMsgID = int(topic)
	default:
		r.ReplyToTopID = int(topic)
	}

	r.SetFlags()

	return r
}

// fromPeer is the sender of a message: nil for a post, which is signed by
// the channel, and the channel for the copy of a post in its discussion
// group.
func fromPeer(m teled.Message) tg.PeerClass {
	switch {
	case m.FwdFromChannelID != 0:
		return &tg.PeerChannel{ChannelID: m.FwdFromChannelID}
	case m.Post:
		return nil
	default:
		return &tg.PeerUser{UserID: m.FromUserID}
	}
}

// dmMessage builds a viewer-relative tg.Message for a DM.
func dmMessage(m teled.Message) *tg.Message {
	msg := &tg.Message{
		ID:      int(m.LocalID),
		Out:     m.Out,
		Post:    m.Post,
		PeerID:  tgPeer(m.Peer),
		Message: m.Text,
		Date:    int(m.Date.Unix()),
		Pinned:  m.Pinned,
	}
	msg.FromID = fromPeer(m)

	if !m.EditDate.IsZero() {
		msg.EditDate = int(m.EditDate.Unix())
	}

	if m.Media != nil {
		msg.Media = photoMedia(*m.Media)
	}

	if m.Poll != nil {
		msg.Media = pollMedia(m.GlobalID, m.Poll)
	}

	if reply := replyHeader(m); reply != nil {
		msg.ReplyTo = reply
	}

	switch {
	case m.FwdFromChannelID != 0:
		// The copy of a post in the discussion group.
		channel := &tg.PeerChannel{ChannelID: m.FwdFromChannelID}
		fwd := tg.MessageFwdHeader{
			FromID: channel, Date: int(m.FwdDate.Unix()), ChannelPost: int(m.FwdChannelPost),
			SavedFromPeer: channel, SavedFromMsgID: int(m.FwdChannelPost),
		}
		fwd.SetFlags()
		msg.SetFwdFrom(fwd)
	case m.FwdFromUserID != 0:
		fwd := tg.MessageFwdHeader{
			FromID: &tg.PeerUser{UserID: m.FwdFromUserID},
			Date:   int(m.FwdDate.Unix()),
		}
		fwd.SetFlags()
		msg.SetFwdFrom(fwd)
	}

	if d := m.Replies; d != nil {
		r := tg.MessageReplies{Comments: true, Replies: d.Count, ChannelID: d.GroupID, MaxID: int(d.MaxID), ReadMaxID: int(d.ReadMaxID)}
		r.SetFlags()
		msg.SetReplies(r)
	}

	if len(m.Reactions) > 0 {
		msg.SetReactions(messageReactions(m.Reactions))
	}

	if markup := decodeMarkup(m.ReplyMarkup); markup != nil {
		msg.SetReplyMarkup(markup)
	}

	ents := decodeEntities(m.Entities)
	if m.Entities == nil {
		ents = messageEntities(m.Text)
	}

	if len(ents) > 0 {
		msg.Entities = ents
	}

	msg.SetFlags()

	return msg
}

// bindCaller binds the requesting session to userID. When the request arrives
// on a temporary key, the binding is made on its permanent key, so it survives
// temp-key rotation and reconnects.
func (h *Handler) bindCaller(ctx context.Context, userID int64) error {
	keyID, ok := callerKeyID(ctx)
	if !ok {
		return errors.New("no session on request")
	}

	keyID, err := h.effectiveKeyID(ctx, keyID)
	if err != nil {
		return err
	}

	return h.db.BindSession(ctx, keyID, userID)
}

// encodeEntities TL-encodes the sender's formatting for storage. No entities
// encode to nil, so the text is scanned for links and mentions instead.
func encodeEntities(ents []tg.MessageEntityClass) ([]byte, error) {
	if len(ents) == 0 {
		return nil, nil
	}

	var b bin.Buffer

	b.PutVectorHeader(len(ents))

	for _, e := range ents {
		if e == nil {
			return nil, errors.New("nil entity")
		}

		if err := e.Encode(&b); err != nil {
			return nil, errors.Wrap(err, "encode entity")
		}
	}

	return b.Raw(), nil
}

// decodeEntities is the inverse of encodeEntities. Stored data that does not
// decode yields no entities: formatting is not worth failing a read over.
func decodeEntities(data []byte) []tg.MessageEntityClass {
	if len(data) == 0 {
		return nil
	}

	b := &bin.Buffer{Buf: data}

	n, err := b.VectorHeader()
	if err != nil {
		return nil
	}

	ents := make([]tg.MessageEntityClass, 0, n)

	for range n {
		e, err := tg.DecodeMessageEntity(b)
		if err != nil {
			return nil
		}

		ents = append(ents, e)
	}

	return ents
}
