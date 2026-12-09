package teled

import (
	"errors"
	"time"
)

// ErrChannelID indicates a channel that does not exist.
var ErrChannelID = errors.New("channel id invalid")

// ErrNotMember indicates a user who is not a member of a channel.
var ErrNotMember = errors.New("not a member")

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
	CreatorID  int64
	Date       time.Time
	Pts        int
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
	ReplyToID   int64 // channel message id, 0 when not a reply
	ReplyMarkup []byte
	Action      []byte

	FwdFromUserID int64
	FwdDate       time.Time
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
