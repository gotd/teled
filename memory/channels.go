package memory

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/gotd/teled"
)

// memChannel is a channel with its members, messages and update log.
type memChannel struct {
	c       teled.Channel
	members map[int64]*teled.ChannelMember
	order   []int64         // members by join date
	msgs    map[int64]int64 // message id -> global id
	log     []teled.UpdateLogEntry
}

func (ch *memChannel) snapshot() teled.Channel {
	c := ch.c
	c.Members = len(ch.members)

	return c
}

// logChange appends a change of n messages to the channel's log.
func (ch *memChannel) logChange(typ string, extra []byte, n int) teled.ChannelChange {
	ch.c.Pts += n
	ch.log = append(ch.log, teled.UpdateLogEntry{
		Pts: ch.c.Pts, PtsCount: n, Type: typ, Extra: extra, Date: time.Now(),
	})

	return teled.ChannelChange{Pts: ch.c.Pts, PtsCount: n}
}

// CreateChannel creates a broadcast channel or a supergroup.
func (d *DB) CreateChannel(_ context.Context, creatorID int64, title, about string, megagroup bool) (teled.Channel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	now := time.Now()
	d.channelSeq++

	ch := &memChannel{
		c: teled.Channel{
			ID: d.channelSeq, AccessHash: genAccessHash(), Title: title, About: about,
			Megagroup: megagroup, CreatorID: creatorID, Date: now,
		},
		members: map[int64]*teled.ChannelMember{},
		msgs:    map[int64]int64{},
	}
	ch.members[creatorID] = &teled.ChannelMember{UserID: creatorID, InviterID: creatorID, Role: teled.RoleCreator, Date: now}
	ch.order = []int64{creatorID}
	d.channels[ch.c.ID] = ch

	return ch.snapshot(), nil
}

// ChannelByID returns a channel.
func (d *DB) ChannelByID(_ context.Context, id int64) (teled.Channel, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[id]
	if !ok {
		return teled.Channel{}, false, nil
	}

	return ch.snapshot(), true, nil
}

// ChannelsByIDs returns the channels that exist among ids.
func (d *DB) ChannelsByIDs(_ context.Context, ids []int64) ([]teled.Channel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var out []teled.Channel

	for _, id := range ids {
		if ch, ok := d.channels[id]; ok {
			out = append(out, ch.snapshot())
		}
	}

	return out, nil
}

// ChannelByUsername returns a public channel.
func (d *DB) ChannelByUsername(_ context.Context, username string) (teled.Channel, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, ch := range d.channels {
		if ch.c.Username != "" && strings.EqualFold(ch.c.Username, username) {
			return ch.snapshot(), true, nil
		}
	}

	return teled.Channel{}, false, nil
}

// EditChannel changes the title, the description or the username.
func (d *DB) EditChannel(_ context.Context, id int64, title, about, username *string) (teled.Channel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[id]
	if !ok {
		return teled.Channel{}, teled.ErrChannelID
	}

	if title != nil {
		ch.c.Title = *title
	}

	if about != nil {
		ch.c.About = *about
	}

	if username != nil {
		ch.c.Username = *username
	}

	return ch.snapshot(), nil
}

// ChannelMember returns a member of a channel.
func (d *DB) ChannelMember(_ context.Context, channelID, userID int64) (teled.ChannelMember, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ChannelMember{}, false, nil
	}

	m, ok := ch.members[userID]
	if !ok {
		return teled.ChannelMember{}, false, nil
	}

	return *m, true, nil
}

// ChannelMembers returns members by join date.
func (d *DB) ChannelMembers(_ context.Context, channelID int64, offset, limit int) ([]teled.ChannelMember, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return nil, teled.ErrChannelID
	}

	var out []teled.ChannelMember

	for i, id := range ch.order {
		if i < offset {
			continue
		}

		if len(out) == limit {
			break
		}

		out = append(out, *ch.members[id])
	}

	return out, nil
}

// JoinChannel adds a member who has read everything sent so far.
func (d *DB) JoinChannel(_ context.Context, channelID, userID, inviterID int64) (teled.ChannelMember, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ChannelMember{}, teled.ErrChannelID
	}

	if _, ok := ch.members[userID]; ok {
		return teled.ChannelMember{}, teled.ErrChatMember
	}

	m := &teled.ChannelMember{
		UserID: userID, InviterID: inviterID, Role: teled.RoleMember, Date: time.Now(),
		ReadInboxMaxID: ch.c.TopMessageID,
	}
	ch.members[userID] = m
	ch.order = append(ch.order, userID)

	return *m, nil
}

// LeaveChannel removes a member.
func (d *DB) LeaveChannel(_ context.Context, channelID, userID int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ErrChannelID
	}

	if _, ok := ch.members[userID]; !ok {
		return teled.ErrNotMember
	}

	delete(ch.members, userID)
	ch.order = slices.DeleteFunc(ch.order, func(id int64) bool { return id == userID })

	return nil
}

// ChannelDialogs returns the channels userID is a member of.
func (d *DB) ChannelDialogs(_ context.Context, userID int64) ([]teled.ChannelDialog, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	var out []teled.ChannelDialog

	for _, ch := range d.channels {
		m, ok := ch.members[userID]
		if !ok {
			continue
		}

		dl := teled.ChannelDialog{Channel: ch.snapshot(), Member: *m, TopDate: ch.c.Date}

		for id, gid := range ch.msgs {
			msg := d.messages[gid]
			if msg.deleted {
				continue
			}

			if id > dl.TopMessageID {
				dl.TopMessageID, dl.TopDate = id, msg.date
			}

			if id > m.ReadInboxMaxID && msg.from != userID {
				dl.UnreadCount++
			}
		}

		out = append(out, dl)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Channel.ID < out[j].Channel.ID })

	return out, nil
}

// SendChannelMessage persists a message with the channel's next id and pts.
func (d *DB) SendChannelMessage(_ context.Context, out teled.ChannelOutgoing) (teled.ChannelSent, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[out.ChannelID]
	if !ok {
		return teled.ChannelSent{}, teled.ErrChannelID
	}

	sender, ok := ch.members[out.FromID]
	if !ok {
		return teled.ChannelSent{}, teled.ErrNotMember
	}

	now := time.Now()
	d.msgSeq++
	ch.c.TopMessageID++

	m := &memMessage{
		globalID: d.msgSeq, from: out.FromID, channel: ch.c.ID, channelMsgID: ch.c.TopMessageID,
		action: out.Action, text: out.Text, date: now, randomID: out.RandomID,
		mediaFileID: out.MediaFileID, entities: out.Entities, fwdFrom: out.FwdFromUserID,
		fwdDate: out.FwdDate, replyMarkup: out.ReplyMarkup,
	}

	if gid, ok := ch.msgs[out.ReplyToID]; ok {
		m.replyTo = gid
	}

	d.messages[m.globalID] = m
	ch.msgs[m.channelMsgID] = m.globalID
	sender.ReadInboxMaxID = m.channelMsgID

	gid := m.globalID
	ch.c.Pts++
	ch.log = append(ch.log, teled.UpdateLogEntry{
		Pts: ch.c.Pts, PtsCount: 1, Type: teled.UpdateNew, GlobalID: &gid,
		Extra: teled.EncodeDeleted([]int64{m.channelMsgID}), Date: now,
	})

	return teled.ChannelSent{ID: m.channelMsgID, GlobalID: gid, Pts: ch.c.Pts, Date: now}, nil
}

// channelMessage converts a channel message as self sees it.
func (d *DB) channelMessage(self int64, ch *memChannel, m *memMessage) teled.Message {
	msg := d.message(self, &memRef{localID: m.channelMsgID, globalID: m.globalID, out: m.from == self}, m)
	msg.Peer = teled.ChannelPeer(ch.c.ID)
	msg.Pinned = m.pinned
	msg.Post = !ch.c.Megagroup
	msg.ReplyToLocalID = 0

	if r, ok := d.messages[m.replyTo]; ok && m.replyTo != 0 {
		msg.ReplyToLocalID = r.channelMsgID
	}

	return msg
}

// channelMessages returns the channel's messages matching keep, newest
// first, up to limit.
func (d *DB) channelMessages(self, channelID int64, limit int, keep func(id int64, m *memMessage) bool) ([]teled.Message, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return nil, teled.ErrChannelID
	}

	ids := make([]int64, 0, len(ch.msgs))
	for id := range ch.msgs {
		ids = append(ids, id)
	}

	slices.Sort(ids)
	slices.Reverse(ids)

	var out []teled.Message

	for _, id := range ids {
		if limit > 0 && len(out) == limit {
			break
		}

		m := d.messages[ch.msgs[id]]
		if m.deleted || !keep(id, m) {
			continue
		}

		out = append(out, d.channelMessage(self, ch, m))
	}

	return out, nil
}

// ChannelHistory returns messages newest first, older than offsetID.
func (d *DB) ChannelHistory(_ context.Context, self, channelID, offsetID int64, limit int) ([]teled.Message, error) {
	return d.channelMessages(self, channelID, limit, func(id int64, _ *memMessage) bool {
		return offsetID <= 0 || id < offsetID
	})
}

// ChannelHistoryAfter returns messages newer than minID, oldest first.
func (d *DB) ChannelHistoryAfter(_ context.Context, self, channelID, minID int64, limit int) ([]teled.Message, error) {
	msgs, err := d.channelMessages(self, channelID, 0, func(id int64, _ *memMessage) bool { return id > minID })
	if err != nil {
		return nil, err
	}

	slices.Reverse(msgs)

	if len(msgs) > limit {
		msgs = msgs[:limit]
	}

	return msgs, nil
}

// SearchChannel returns messages whose text matches query.
func (d *DB) SearchChannel(_ context.Context, self, channelID int64, query string, limit int) ([]teled.Message, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return nil, nil
	}

	return d.channelMessages(self, channelID, limit, func(_ int64, m *memMessage) bool {
		return strings.Contains(strings.ToLower(m.text), query)
	})
}

// ChannelPinned returns the pinned messages.
func (d *DB) ChannelPinned(_ context.Context, self, channelID int64, limit int) ([]teled.Message, error) {
	return d.channelMessages(self, channelID, limit, func(_ int64, m *memMessage) bool { return m.pinned })
}

// ChannelMessages returns the messages among ids.
func (d *DB) ChannelMessages(_ context.Context, self, channelID int64, ids []int64) ([]teled.Message, error) {
	return d.channelMessages(self, channelID, 0, func(id int64, _ *memMessage) bool { return slices.Contains(ids, id) })
}

// channelMsg returns a live message of a channel.
func (d *DB) channelMsg(channelID, id int64) (*memChannel, *memMessage, error) {
	ch, ok := d.channels[channelID]
	if !ok {
		return nil, nil, teled.ErrChannelID
	}

	gid, ok := ch.msgs[id]
	if !ok || d.messages[gid].deleted {
		return nil, nil, teled.ErrMessageID
	}

	return ch, d.messages[gid], nil
}

// EditChannelMessage applies an edit.
func (d *DB) EditChannelMessage(_ context.Context, channelID, id int64, edit teled.MessageEdit) (teled.ChannelChange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, m, err := d.channelMsg(channelID, id)
	if err != nil {
		return teled.ChannelChange{}, err
	}

	if edit.Text != nil {
		m.text = *edit.Text
		m.entities = edit.Entities
	}

	m.replyMarkup = edit.ReplyMarkup
	m.editDate = time.Now()

	c := ch.logChange(teled.UpdateEdit, teled.EncodeDeleted([]int64{id}), 1)
	c.IDs = []int64{id}

	return c, nil
}

// DeleteChannelMessages deletes the messages among ids.
func (d *DB) DeleteChannelMessages(_ context.Context, channelID int64, ids []int64) (teled.ChannelChange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ChannelChange{}, teled.ErrChannelID
	}

	var deleted []int64

	for _, id := range ids {
		if gid, ok := ch.msgs[id]; ok && !d.messages[gid].deleted && !slices.Contains(deleted, id) {
			d.messages[gid].deleted = true
			deleted = append(deleted, id)
		}
	}

	if len(deleted) == 0 {
		return teled.ChannelChange{Pts: ch.c.Pts}, nil
	}

	c := ch.logChange(teled.UpdateDelete, teled.EncodeDeleted(deleted), len(deleted))
	c.IDs = deleted

	return c, nil
}

// PinChannelMessage pins or unpins a message.
func (d *DB) PinChannelMessage(_ context.Context, channelID, id int64, pinned bool) (teled.ChannelChange, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, m, err := d.channelMsg(channelID, id)
	if err != nil {
		return teled.ChannelChange{}, err
	}

	m.pinned = pinned
	c := ch.logChange(teled.UpdatePin, teled.EncodePinned(teled.ChannelPeer(channelID), []int64{id}, pinned), 1)
	c.IDs = []int64{id}

	return c, nil
}

// SetChannelReaction sets or removes a member's reaction.
func (d *DB) SetChannelReaction(_ context.Context, channelID, id, userID int64, emoji string) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	_, m, err := d.channelMsg(channelID, id)
	if err != nil {
		return err
	}

	if emoji == "" {
		delete(m.reactions, userID)

		return nil
	}

	if m.reactions == nil {
		m.reactions = make(map[int64]memReaction)
	}

	m.reactions[userID] = memReaction{emoji: emoji, date: time.Now()}

	return nil
}

// ReadChannel marks the channel read by a member up to maxID.
func (d *DB) ReadChannel(_ context.Context, channelID, userID, maxID int64) (teled.ChannelRead, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ChannelRead{}, teled.ErrChannelID
	}

	mb, ok := ch.members[userID]
	if !ok {
		return teled.ChannelRead{}, teled.ErrNotMember
	}

	maxID = min(maxID, ch.c.TopMessageID)
	prev := mb.ReadInboxMaxID
	res := teled.ChannelRead{MaxID: max(prev, maxID)}
	senders := map[int64]int64{}

	for id, gid := range ch.msgs {
		m := d.messages[gid]
		if m.deleted || m.from == userID {
			continue
		}

		switch {
		case id > prev && id <= maxID:
			senders[m.from] = max(senders[m.from], id)
		case id > res.MaxID:
			res.UnreadCount++
		}
	}

	mb.ReadInboxMaxID = res.MaxID

	for from, id := range senders {
		s, ok := ch.members[from]
		if !ok || id <= s.ReadOutboxMaxID {
			continue
		}

		s.ReadOutboxMaxID = id
		res.Receipts = append(res.Receipts, teled.Receipt{UserID: from, MaxID: id})
	}

	sort.Slice(res.Receipts, func(i, j int) bool { return res.Receipts[i].UserID < res.Receipts[j].UserID })

	return res, nil
}

// ChannelDifference returns the log entries after sincePts.
func (d *DB) ChannelDifference(_ context.Context, channelID int64, sincePts, limit int) ([]teled.UpdateLogEntry, int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return nil, 0, teled.ErrChannelID
	}

	var out []teled.UpdateLogEntry

	for _, e := range ch.log {
		if e.Pts > sincePts && len(out) < limit {
			out = append(out, e)
		}
	}

	return out, ch.c.Pts, nil
}
