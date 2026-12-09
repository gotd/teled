package teled

import "time"

// Message is a message of a private chat or a basic group from the
// perspective of one account (the viewer).
type Message struct {
	GlobalID   int64     // canonical id, shared by all participants
	LocalID    int64     // viewer's per-account message id
	FromUserID int64     // sender
	Peer       int64     // the conversation: the other user, or ChatPeer of a group
	Out        bool      // true if the viewer is the sender
	Text       string    // message text
	Date       time.Time // sent time
	EditDate   time.Time // zero if never edited
	RandomID   int64     // sender-provided dedup id
	Media      *File     // attached media, nil when text-only
	Poll       *Poll     // the poll, nil for none

	// Entities are the sender's formatting, TL-encoded; nil when the sender
	// gave none (then they are detected from the text).
	Entities []byte
	// ReplyToLocalID is the viewer's id of the message this one replies to,
	// 0 when it is not a reply or the viewer has no copy of it.
	ReplyToLocalID int64

	FwdFromUserID int64     // original sender of a forwarded message, 0 otherwise
	FwdDate       time.Time // original send time of a forwarded message

	Pinned bool // pinned by (or for) the viewer
	// Post is a post of a broadcast channel.
	Post bool
	// TopicID is the forum topic of a channel message, or in a supergroup
	// that is not a forum the first message of its reply thread; 0 for none
	// (General in a forum). A topic's topicCreate message is in the topic
	// itself.
	TopicID int64
	// Forum is a message of a forum.
	Forum bool
	// FwdFromChannelID and FwdChannelPost mark the automatic copy of a
	// channel post in its discussion group.
	FwdFromChannelID int64
	FwdChannelPost   int64
	// Replies is the comment thread of a channel post, nil for none.
	Replies *Discussion
	// Action is the TL-encoded MessageAction of a service message, nil for
	// a regular one.
	Action []byte
	// ReplyMarkup is the bot's keyboard (a TL-encoded ReplyMarkupClass), nil
	// when there is none.
	ReplyMarkup []byte
	// Reactions are the participants' reactions, newest first.
	Reactions []Reaction
}

// Reaction is one user's reaction to a message. A user has at most one
// reaction per message.
type Reaction struct {
	UserID int64
	Emoji  string
	Date   time.Time
	My     bool // the reaction is the viewer's own
}

// ReactionResult is the outcome of setting a reaction: the message as each
// participant knows it.
type ReactionResult struct {
	GlobalID int64
	Peer     int64
	Others   []Recipient // the other users' copies; Pts is unused
}

// Outgoing is a DM to persist.
type Outgoing struct {
	// PeerID is a peer key: the user, or ChatPeer of a group, whose current
	// members all get a copy.
	FromID, PeerID int64
	Text           string
	Entities       []byte // TL-encoded, nil to detect from the text
	RandomID       int64  // sender-provided dedup id
	MediaFileID    int64  // stored media to attach, 0 for none
	Poll           *Poll  // a poll to attach, nil for none
	// ReplyToLocalID is the sender's id of the message replied to; an id the
	// sender does not have is ignored.
	ReplyToLocalID int64
	FwdFromUserID  int64 // original sender when forwarding, 0 otherwise
	FwdDate        time.Time
	// ReplyMarkup is a bot's keyboard, TL-encoded; nil for none.
	ReplyMarkup []byte
	// Action makes a service message: a TL-encoded MessageAction.
	Action []byte
}

// MessageEdit is a change to a sent message.
type MessageEdit struct {
	// Text replaces the text and Entities the entities (TL-encoded, nil to
	// detect from the text); a nil Text keeps both.
	Text     *string
	Entities []byte
	// ReplyMarkup replaces the keyboard, nil removes it, as in Telegram,
	// where an edit without reply_markup drops the inline keyboard.
	ReplyMarkup []byte
}

// Dialog is one conversation in an account's dialog list.
type Dialog struct {
	Peer            int64
	TopMessageID    int64
	ReadInboxMaxID  int64 // max incoming id the owner has read
	ReadOutboxMaxID int64 // max of the owner's outgoing ids the peer has read
	UnreadCount     int
	Draft           *Draft // unsent draft for this conversation, nil when none
	FolderID        int    // FolderMain or FolderArchive
}

// FolderPeer is a dialog with the folder it is in.
type FolderPeer struct {
	Peer     int64 `json:"peer"`
	FolderID int   `json:"folder"`
}

// Draft is a saved, unsent message for a conversation.
type Draft struct {
	Peer int64
	Text string
	Date time.Time
}

// EditResult is the outcome of editing a message.
type EditResult struct {
	GlobalID    int64
	SelfLocalID int64
	SelfPts     int
	Peer        int64 // the conversation
	// Recipients are the other participants' copies, each with the pts of
	// the edit.
	Recipients []Recipient
	Date       time.Time
	EditDate   time.Time
}

// PinResult is the outcome of pinning or unpinning a message.
type PinResult struct {
	GlobalID int64
	Pts      int // the caller's pts for the pin
	// Peers are the other participants the pin applies to, with their own
	// local id of the message; empty for a one-sided pin or a self-chat.
	Peers []PeerPinned
}

// PeerPinned is the part of a pin seen by another participant.
type PeerPinned struct {
	UserID  int64
	LocalID int64
	Pts     int
}

// DeleteResult is the outcome of deleting messages.
type DeleteResult struct {
	Pts      int
	PtsCount int
	LocalIDs []int64 // the caller's local ids actually deleted
	// Peers are the other participants whose copies went too: a delete
	// removes the canonical message, so it is gone for both.
	Peers []PeerDeleted
}

// PeerDeleted is the part of a delete seen by another participant: its own
// local ids and the pts allocated to it.
type PeerDeleted struct {
	UserID   int64
	LocalIDs []int64
	Pts      int
	PtsCount int
}

// SentMessage is the result of persisting a message: the per-account local
// ids and pts allocated for each participant.
type SentMessage struct {
	GlobalID      int64
	Date          time.Time
	SenderLocalID int64
	SenderPts     int
	SelfChat      bool // true when sender == peer (no separate recipient copy)
	// Recipients are the copies of the other participants: the peer of a
	// private chat, the other members of a group.
	Recipients []Recipient
}
