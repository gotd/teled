package teled

import (
	"errors"
	"time"
)

// ErrChannelID indicates a channel that does not exist.
var ErrChannelID = errors.New("channel id invalid")

// ErrNotMember indicates a user who is not a member of a channel.
var ErrNotMember = errors.New("not a member")

// ErrTopicID indicates a forum topic that does not exist.
var ErrTopicID = errors.New("topic id invalid")

// GeneralTopicID is the id of a forum's General topic, which holds the
// messages sent to no other topic.
const GeneralTopicID = 1

// Channel roles.
const (
	RoleMember  = "member"
	RoleAdmin   = "admin"
	RoleCreator = "creator"
)

// Channel is a broadcast channel or a supergroup (Megagroup). Unlike a basic
// group, its messages are not copied to the members: they have one id
// sequence and one pts sequence per channel, and every member reads the same
// messages.
type Channel struct {
	ID         int64
	AccessHash int64
	Title      string
	About      string
	Username   string // empty for a private channel
	Megagroup  bool
	// Forum is a supergroup whose messages are split into topics.
	Forum bool
	// LinkedChatID is the discussion group of a broadcast channel, or the
	// channel whose discussion group this supergroup is; 0 for none.
	LinkedChatID int64
	CreatorID    int64
	Date         time.Time
	Pts          int
	// TopMessageID is the newest message id, deleted ones included.
	TopMessageID int64
	Members      int
}

// ChannelMember is a member of a channel with their read state.
type ChannelMember struct {
	UserID    int64
	InviterID int64
	Role      string
	Date      time.Time
	// ReadInboxMaxID is the newest message the member has read.
	ReadInboxMaxID int64
	// ReadOutboxMaxID is the newest of the member's messages someone else
	// has read.
	ReadOutboxMaxID int64
}

// CanPost reports whether the member may send messages: anyone in a
// supergroup, admins in a broadcast channel.
func (m ChannelMember) CanPost(c Channel) bool {
	return c.Megagroup || m.Role != RoleMember
}

// ChannelDialog is a channel in a member's dialog list.
type ChannelDialog struct {
	Channel Channel
	Member  ChannelMember
	// TopMessageID is the newest message not deleted.
	TopMessageID int64
	TopDate      time.Time
	UnreadCount  int
}

// ChannelOutgoing is a message to a channel.
type ChannelOutgoing struct {
	ChannelID   int64
	FromID      int64
	Text        string
	Entities    []byte
	RandomID    int64
	MediaFileID int64
	Poll        *Poll // a poll to attach, nil for none
	ReplyToID   int64 // channel message id, 0 when not a reply
	// TopicID is the forum topic the message goes to, or in a supergroup
	// that is not a forum the first message of its reply thread; 0 for
	// none (General in a forum).
	TopicID     int64
	ReplyMarkup []byte
	Action      []byte

	FwdFromUserID int64
	FwdDate       time.Time
	// FwdFromChannelID and FwdChannelPost make the automatic copy of a
	// channel post in its discussion group, shown as sent by the channel.
	FwdFromChannelID int64
	FwdChannelPost   int64
}

// ChannelSent is a persisted channel message.
type ChannelSent struct {
	ID       int64
	GlobalID int64
	Pts      int
	Date     time.Time
}

// ChannelRead is the outcome of a member reading a channel.
type ChannelRead struct {
	MaxID       int64
	UnreadCount int
	// Receipts are the senders whose messages were read, with the newest of
	// their messages read; Pts is unused.
	Receipts []Receipt
}

// ChannelChange is a logged change of a channel: its pts after the change.
type ChannelChange struct {
	Pts      int
	PtsCount int
	IDs      []int64 // the messages changed
}

// Topic is a forum topic. Its id is the id of the topicCreate service
// message that started it; the General topic has GeneralTopicID.
type Topic struct {
	ID        int64
	Title     string
	IconColor int
	CreatorID int64
	Date      time.Time
	Closed    bool
	// TopMessageID is the newest message of the topic not deleted, sent at
	// TopDate.
	TopMessageID int64
	TopDate      time.Time
	// ReadInboxMaxID, ReadOutboxMaxID and UnreadCount are the viewer's read
	// state of the topic.
	ReadInboxMaxID  int64
	ReadOutboxMaxID int64
	UnreadCount     int
}

// Discussion is the comment thread of a channel post: the post's copy in the
// channel's discussion group (Root) and the comments, which reply to it.
type Discussion struct {
	PostID  int64
	GroupID int64
	RootID  int64
	// Count is the number of comments, MaxID the newest of them.
	Count int
	MaxID int64
	// ReadMaxID is the newest comment the viewer has read.
	ReadMaxID int64
}
