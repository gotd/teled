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
	topics  map[int64]*memTopic // forum topics by id
	// reads are the members' read states of topics and reply threads:
	// thread id -> user id -> state.
	reads map[int64]map[int64]*memTopicRead
}

// memTopic is a forum topic.
type memTopic struct {
	t teled.Topic
}

// memTopicRead is a member's read state of a topic.
type memTopicRead struct {
	inbox, outbox int64
}

// topicKey is the topic of a message: General when it has none.
func topicKey(topic int64) int64 {
	if topic == 0 {
		return teled.GeneralTopicID
	}

	return topic
}

// read returns userID's read state of a topic or thread, creating it.
func (ch *memChannel) read(thread, userID int64) *memTopicRead {
	if ch.reads[thread] == nil {
		ch.reads[thread] = map[int64]*memTopicRead{}
	}

	r, ok := ch.reads[thread][userID]
	if !ok {
		r = &memTopicRead{}
		ch.reads[thread][userID] = r
	}

	return r
}

// readInbox is the newest message of topic userID has read: of the topic,
// or of the whole channel.
func (ch *memChannel) readInbox(userID, topic int64) int64 {
	m, ok := ch.members[userID]
	if !ok {
		return 0
	}

	read := m.ReadInboxMaxID

	if r, ok := ch.reads[topicKey(topic)][userID]; ok {
		read = max(read, r.inbox)
	}

	return read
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
		topics:  map[int64]*memTopic{},
		reads:   map[int64]map[int64]*memTopicRead{},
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

			if msg.from != userID && id > ch.readInbox(userID, msg.topic) {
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

	return d.sendChannel(out, nil)
}

// sendChannel persists a message; before runs on it first, under the lock.
func (d *DB) sendChannel(out teled.ChannelOutgoing, before func(ch *memChannel, m *memMessage)) (teled.ChannelSent, error) {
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
		fwdDate: out.FwdDate, replyMarkup: out.ReplyMarkup, topic: out.TopicID,
		fwdChannel: out.FwdFromChannelID, fwdPost: out.FwdChannelPost, poll: newPoll(out.Poll),
	}

	if gid, ok := ch.msgs[out.ReplyToID]; ok {
		m.replyTo = gid
	}

	if before != nil {
		before(ch, m)
	}

	d.messages[m.globalID] = m
	ch.msgs[m.channelMsgID] = m.globalID

	// Posting reads what came before: in a forum, only the topic.
	if _, ok := ch.topics[topicKey(m.topic)]; ok && ch.c.Forum {
		ch.read(topicKey(m.topic), out.FromID).inbox = m.channelMsgID
	} else {
		sender.ReadInboxMaxID = m.channelMsgID
	}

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
	msg.TopicID = m.topic
	msg.Forum = ch.c.Forum
	msg.FwdFromChannelID, msg.FwdChannelPost = m.fwdChannel, m.fwdPost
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

// inTopic reports whether a message is in topicID, any topic for 0.
func inTopic(m *memMessage, topicID int64) bool {
	return topicID == 0 || topicKey(m.topic) == topicID
}

// ChannelHistory returns messages newest first, older than offsetID.
func (d *DB) ChannelHistory(_ context.Context, self, channelID, topicID, offsetID int64, limit int) ([]teled.Message, error) {
	return d.channelMessages(self, channelID, limit, func(id int64, m *memMessage) bool {
		return (offsetID <= 0 || id < offsetID) && inTopic(m, topicID)
	})
}

// ChannelHistoryAfter returns messages newer than minID, oldest first.
func (d *DB) ChannelHistoryAfter(_ context.Context, self, channelID, topicID, minID int64, limit int) ([]teled.Message, error) {
	msgs, err := d.channelMessages(self, channelID, 0, func(id int64, m *memMessage) bool {
		return id > minID && inTopic(m, topicID)
	})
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

// SetForum turns a supergroup into a forum or back.
func (d *DB) SetForum(_ context.Context, channelID int64, forum bool) (teled.Channel, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.Channel{}, teled.ErrChannelID
	}

	ch.c.Forum = forum

	if _, ok := ch.topics[teled.GeneralTopicID]; forum && !ok {
		ch.topics[teled.GeneralTopicID] = &memTopic{
			t: teled.Topic{
				ID: teled.GeneralTopicID, Title: "General", CreatorID: ch.c.CreatorID, Date: time.Now(),
			},
		}
	}

	return ch.snapshot(), nil
}

// CreateTopic posts the topicCreate message and starts a topic with its id.
func (d *DB) CreateTopic(_ context.Context, out teled.ChannelOutgoing, title string, iconColor int) (teled.ChannelSent, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	return d.sendChannel(out, func(ch *memChannel, m *memMessage) {
		m.topic = m.channelMsgID
		ch.topics[m.topic] = &memTopic{
			t: teled.Topic{
				ID: m.topic, Title: title, IconColor: iconColor, CreatorID: out.FromID, Date: m.date,
			},
		}
	})
}

// EditTopic changes the title of a topic or closes it.
func (d *DB) EditTopic(_ context.Context, channelID, topicID int64, title *string, closed *bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ErrChannelID
	}

	t, ok := ch.topics[topicID]
	if !ok {
		return teled.ErrTopicID
	}

	if title != nil {
		t.t.Title = *title
	}

	if closed != nil {
		t.t.Closed = *closed
	}

	return nil
}

// Topics returns the topics of a forum, those with the newest message first.
func (d *DB) Topics(_ context.Context, self, channelID int64) ([]teled.Topic, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return nil, teled.ErrChannelID
	}

	byID := map[int64]*teled.Topic{}

	var out []*teled.Topic

	for id, t := range ch.topics {
		v := t.t
		v.TopDate = v.Date
		v.ReadInboxMaxID = ch.readInbox(self, id)

		if r, ok := ch.reads[id][self]; ok {
			v.ReadOutboxMaxID = r.outbox
		}

		byID[id] = &v
		out = append(out, &v)
	}

	for id, gid := range ch.msgs {
		m := d.messages[gid]
		t, ok := byID[topicKey(m.topic)]

		if m.deleted || !ok {
			continue
		}

		if id > t.TopMessageID {
			t.TopMessageID, t.TopDate = id, m.date
		}

		if m.from != self && id > t.ReadInboxMaxID {
			t.UnreadCount++
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].TopMessageID != out[j].TopMessageID {
			return out[i].TopMessageID > out[j].TopMessageID
		}

		return out[i].ID > out[j].ID
	})

	res := make([]teled.Topic, len(out))
	for i, t := range out {
		res[i] = *t
	}

	return res, nil
}

// ReadTopic marks a topic read by a member up to maxID.
func (d *DB) ReadTopic(_ context.Context, channelID, topicID, userID, maxID int64) (teled.ChannelRead, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ChannelRead{}, teled.ErrChannelID
	}

	if _, ok := ch.members[userID]; !ok {
		return teled.ChannelRead{}, teled.ErrNotMember
	}

	_, topic := ch.topics[topicID]
	_, root := ch.msgs[topicID]

	if !topic && (ch.c.Forum || !root) {
		return teled.ChannelRead{}, teled.ErrTopicID
	}

	maxID = min(maxID, ch.c.TopMessageID)
	prev := ch.readInbox(userID, topicID)
	res := teled.ChannelRead{MaxID: max(prev, maxID)}
	senders := map[int64]int64{}

	for id, gid := range ch.msgs {
		m := d.messages[gid]
		if m.deleted || m.from == userID || topicKey(m.topic) != topicID {
			continue
		}

		switch {
		case id > prev && id <= maxID:
			senders[m.from] = max(senders[m.from], id)
		case id > res.MaxID:
			res.UnreadCount++
		}
	}

	ch.read(topicID, userID).inbox = res.MaxID

	for from, id := range senders {
		if _, ok := ch.members[from]; !ok {
			continue
		}

		r := ch.read(topicID, from)
		if id <= r.outbox {
			continue
		}

		r.outbox = id
		res.Receipts = append(res.Receipts, teled.Receipt{UserID: from, MaxID: id})
	}

	sort.Slice(res.Receipts, func(i, j int) bool { return res.Receipts[i].UserID < res.Receipts[j].UserID })

	return res, nil
}

// SetLinkedChat links a broadcast channel with its discussion group.
func (d *DB) SetLinkedChat(_ context.Context, channelID, groupID int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return teled.ErrChannelID
	}

	var group *memChannel
	if groupID != 0 {
		if group, ok = d.channels[groupID]; !ok {
			return teled.ErrChannelID
		}
	}

	for _, c := range []*memChannel{ch, group} {
		if c == nil {
			continue
		}

		if old, ok := d.channels[c.c.LinkedChatID]; ok {
			old.c.LinkedChatID = 0
		}
	}

	ch.c.LinkedChatID = groupID
	if group != nil {
		group.c.LinkedChatID = channelID
	}

	return nil
}

// Discussions returns the comment threads of posts of a broadcast channel.
func (d *DB) Discussions(_ context.Context, self, channelID int64, postIDs []int64) ([]teled.Discussion, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	ch, ok := d.channels[channelID]
	if !ok {
		return nil, teled.ErrChannelID
	}

	group, ok := d.channels[ch.c.LinkedChatID]
	if !ok {
		return nil, nil
	}

	roots := map[int64]*teled.Discussion{}

	for id, gid := range group.msgs {
		m := d.messages[gid]
		if m.deleted || m.fwdChannel != channelID || !slices.Contains(postIDs, m.fwdPost) {
			continue
		}

		roots[id] = &teled.Discussion{
			PostID: m.fwdPost, GroupID: group.c.ID, RootID: id, ReadMaxID: group.readInbox(self, id),
		}
	}

	for id, gid := range group.msgs {
		m := d.messages[gid]
		if t, ok := roots[m.topic]; ok && !m.deleted {
			t.Count++
			t.MaxID = max(t.MaxID, id)
		}
	}

	out := make([]teled.Discussion, 0, len(roots))
	for _, t := range roots {
		t.ReadMaxID = min(t.ReadMaxID, t.MaxID)
		out = append(out, *t)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].PostID < out[j].PostID })

	return out, nil
}
