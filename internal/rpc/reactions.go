package rpc

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// availableReactions are the emoji a message can be reacted with, as
// messages.getAvailableReactions lists them. messages.sendReaction rejects
// any other.
var availableReactions = []struct{ emoji, title string }{
	{"👍", "Thumbs Up"},
	{"👎", "Thumbs Down"},
	{"❤", "Red Heart"},
	{"🔥", "Fire"},
	{"🥰", "Smiling Face with Hearts"},
	{"👏", "Clapping Hands"},
	{"😁", "Beaming Face"},
	{"🤔", "Thinking Face"},
	{"🤯", "Exploding Head"},
	{"😱", "Screaming Face"},
	{"🤬", "Face with Symbols on Mouth"},
	{"😢", "Crying Face"},
	{"🎉", "Party Popper"},
	{"🤩", "Star-Struck"},
	{"🙏", "Folded Hands"},
	{"👌", "OK Hand"},
	{"😍", "Smiling Face with Heart-Eyes"},
	{"🤣", "Rolling on the Floor Laughing"},
	{"💯", "Hundred Points"},
	{"⚡", "High Voltage"},
	{"🏆", "Trophy"},
	{"💔", "Broken Heart"},
	{"😭", "Loudly Crying Face"},
	{"👀", "Eyes"},
	{"🤝", "Handshake"},
	{"😎", "Smiling Face with Sunglasses"},
}

// reactionAvailable reports whether emoji is one of availableReactions.
func reactionAvailable(emoji string) bool {
	for _, r := range availableReactions {
		if r.emoji == emoji {
			return true
		}
	}

	return false
}

// reactionsHash is a stable hash over availableReactions, so clients can
// cache the list.
func reactionsHash() int {
	var h uint32

	for _, r := range availableReactions {
		for _, b := range []byte(r.emoji) {
			h = h*31 + uint32(b)
		}
	}

	return int(h & 0x7fffffff)
}

// messagesGetAvailableReactions lists availableReactions. teled has no
// animations for them, so every icon is documentEmpty.
func (h *Handler) messagesGetAvailableReactions(_ context.Context, hash int) (tg.MessagesAvailableReactionsClass, error) {
	listHash := reactionsHash()
	if hash == listHash {
		return &tg.MessagesAvailableReactionsNotModified{}, nil
	}

	out := &tg.MessagesAvailableReactions{Hash: listHash}

	for _, r := range availableReactions {
		empty := &tg.DocumentEmpty{}
		out.Reactions = append(out.Reactions, tg.AvailableReaction{
			Reaction:          r.emoji,
			Title:             r.title,
			StaticIcon:        empty,
			AppearAnimation:   empty,
			SelectAnimation:   empty,
			ActivateAnimation: empty,
			EffectAnimation:   empty,
		})
	}

	return out, nil
}

// messagesSendReaction sets the caller's reaction to a message, replacing
// any earlier one; an empty list removes it. Only one emoji reaction per
// user is kept, as for a Telegram account without Premium.
func (h *Handler) messagesSendReaction(ctx context.Context, req *tg.MessagesSendReactionRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	var emoji string

	switch len(req.Reaction) {
	case 0:
	case 1:
		r, ok := req.Reaction[0].(*tg.ReactionEmoji)
		if !ok || !reactionAvailable(r.Emoticon) {
			return nil, tgerr.New(400, "REACTION_INVALID")
		}

		emoji = r.Emoticon
	default:
		return nil, tgerr.New(400, "REACTIONS_TOO_MANY")
	}

	if peer.isChannel {
		return h.reactChannel(ctx, caller, peer, int64(req.MsgID), emoji)
	}

	m, ok, err := h.db.MessageByLocal(ctx, caller.ID, int64(req.MsgID))
	if err != nil {
		return nil, h.internal(ctx, "reaction message", err)
	}

	if !ok || m.Peer != peer.key {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	res, err := h.db.SetReaction(ctx, caller.ID, int64(req.MsgID), emoji)
	if err != nil {
		if errors.Is(err, teled.ErrMessageID) {
			return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
		}

		return nil, h.internal(ctx, "send reaction", err)
	}

	own, ok, err := h.db.MessageByGlobal(ctx, caller.ID, res.GlobalID)
	if err != nil {
		return nil, h.internal(ctx, "reacted message", err)
	}

	if !ok {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	now := int(time.Now().Unix())

	for _, rc := range res.Others {
		theirs, ok, err := h.db.MessageByGlobal(ctx, rc.UserID, res.GlobalID)
		if err != nil || !ok {
			continue
		}

		e := newEntities()
		e.message(theirs)
		h.pushWith(ctx, rc.UserID, now, e, reactionsUpdate(theirs))
	}

	e := newEntities()
	e.message(own)

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "reaction entities", err)
	}

	return &tg.Updates{
		Updates: []tg.UpdateClass{reactionsUpdate(own)},
		Users:   users,
		Chats:   chats,
		Date:    now,
	}, nil
}

// messagesGetMessagesReactions returns the reactions of the caller's
// messages with a peer, one updateMessageReactions each. Ids the caller does
// not have in that conversation are skipped.
func (h *Handler) messagesGetMessagesReactions(ctx context.Context, req *tg.MessagesGetMessagesReactionsRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	out := &tg.Updates{Date: int(time.Now().Unix())}
	e := newEntities()
	e.peer(peer.key)

	if peer.isChannel {
		if err := peer.readable(); err != nil {
			return nil, err
		}

		ids := make([]int64, 0, len(req.ID))
		for _, id := range req.ID {
			ids = append(ids, int64(id))
		}

		msgs, err := h.db.ChannelMessages(ctx, caller.ID, peer.channel.ID, ids)
		if err != nil {
			return nil, h.internal(ctx, "reactions messages", err)
		}

		for _, m := range msgs {
			out.Updates = append(out.Updates, reactionsUpdate(m))
		}

		if out.Users, out.Chats, err = h.resolve(ctx, caller.ID, e); err != nil {
			return nil, h.internal(ctx, "reactions entities", err)
		}

		return out, nil
	}

	for _, id := range req.ID {
		m, ok, err := h.db.MessageByLocal(ctx, caller.ID, int64(id))
		if err != nil {
			return nil, h.internal(ctx, "reactions message", err)
		}

		if !ok || m.Peer != peer.key {
			continue
		}

		out.Updates = append(out.Updates, reactionsUpdate(m))
		e.message(m)
	}

	out.Users, out.Chats, err = h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "reactions entities", err)
	}

	return out, nil
}

// reactionsUpdate builds the updateMessageReactions of the viewer's message.
// Like in Telegram it carries no pts, so updates.getDifference does not
// replay it.
func reactionsUpdate(m teled.Message) *tg.UpdateMessageReactions {
	u := &tg.UpdateMessageReactions{
		Peer:      tgPeer(m.Peer),
		MsgID:     int(m.LocalID),
		Reactions: messageReactions(m.Reactions),
	}
	u.SetFlags()

	return u
}

// messageReactions renders reactions (newest first) for the viewer: a count
// per emoji, the viewer's own marked with chosen_order, and in a private chat
// the list of who reacted.
func messageReactions(reactions []teled.Reaction) tg.MessageReactions {
	out := tg.MessageReactions{
		CanSeeList:      true,
		RecentReactions: []tg.MessagePeerReaction{},
		Results:         []tg.ReactionCount{},
	}

	byEmoji := map[string]int{} // emoji -> index in Results

	// The oldest reaction of an emoji places it first among equal counts.
	for i := len(reactions) - 1; i >= 0; i-- {
		r := reactions[i]

		idx, ok := byEmoji[r.Emoji]
		if !ok {
			idx = len(out.Results)
			byEmoji[r.Emoji] = idx
			out.Results = append(out.Results, tg.ReactionCount{Reaction: &tg.ReactionEmoji{Emoticon: r.Emoji}})
		}

		out.Results[idx].Count++
		if r.My {
			// The order of the viewer's choice, from 1: only one is allowed.
			out.Results[idx].SetChosenOrder(1)
		}
	}

	sort.SliceStable(out.Results, func(i, j int) bool { return out.Results[i].Count > out.Results[j].Count })

	for _, r := range reactions {
		pr := tg.MessagePeerReaction{
			My:       r.My,
			PeerID:   &tg.PeerUser{UserID: r.UserID},
			Date:     int(r.Date.Unix()),
			Reaction: &tg.ReactionEmoji{Emoticon: r.Emoji},
		}
		pr.SetFlags()
		out.RecentReactions = append(out.RecentReactions, pr)
	}

	out.SetFlags()

	return out
}
