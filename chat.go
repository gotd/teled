package teled

import (
	"errors"
	"time"
)

// Peer keys identify a conversation of an account: the user id of a private
// chat, the negated id of a basic group, or ChannelPeer of a channel, as in
// the Bot API. Dialogs, drafts, folders and the update log are keyed by them.

// ChatPeer returns the peer key of a basic group.
func ChatPeer(chatID int64) int64 { return -chatID }

// PeerChat returns the group id of a peer key; ok is false for a user or
// a channel.
func PeerChat(peer int64) (chatID int64, ok bool) {
	if peer < 0 && peer > channelPeerBase {
		return -peer, true
	}

	return 0, false
}

// channelPeerBase offsets the peer keys of channels, as -100… in the Bot API.
const channelPeerBase = -1_000_000_000_000

// ChannelPeer returns the peer key of a channel or a supergroup.
func ChannelPeer(channelID int64) int64 { return channelPeerBase - channelID }

// PeerChannel returns the channel id of a peer key; ok is false for a user
// or a basic group.
func PeerChannel(peer int64) (channelID int64, ok bool) {
	if peer <= channelPeerBase {
		return channelPeerBase - peer, true
	}

	return 0, false
}

// ErrChatID indicates a chat that does not exist or a member who is not in it.
var ErrChatID = errors.New("chat id invalid")

// ErrChatMember indicates a user who is already a member.
var ErrChatMember = errors.New("already a member")

// Chat is a basic group.
type Chat struct {
	ID        int64
	Title     string
	CreatorID int64
	Date      time.Time
	// Version grows with every change of the members.
	Version int
	Members []ChatMember
}

// ChatMember is a member of a basic group.
type ChatMember struct {
	UserID    int64
	InviterID int64
	Date      time.Time
}

// Member reports whether userID is a member of the chat.
func (c Chat) Member(userID int64) bool {
	for _, m := range c.Members {
		if m.UserID == userID {
			return true
		}
	}

	return false
}

// Recipient is a copy of a sent message delivered to another account.
type Recipient struct {
	UserID  int64
	LocalID int64
	Pts     int
	// FolderPts is the recipient's pts for taking the chat out of their
	// archive, which an incoming message does; 0 when it was not archived.
	FolderPts int
}
