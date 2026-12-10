package teled

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrMessageID indicates a referenced message does not exist or is not editable
// by the caller. DB implementations return it from EditMessage so callers can
// translate it into the appropriate RPC error.
var ErrMessageID = errors.New("message id invalid")

// Update log entry types. UpdateLogEntry.Type holds one of these, telling
// consumers how to interpret the entry (and its Extra payload).
const (
	UpdateNew        = "new"        // a new message; GlobalID set, no Extra
	UpdateEdit       = "edit"       // an edited message; GlobalID set, no Extra
	UpdateDelete     = "delete"     // deleted messages; Extra carries local ids
	UpdateReadInbox  = "readinbox"  // inbox read; Extra carries peer and max id
	UpdateReadOutbox = "readoutbox" // a peer read the caller's messages; Extra carries peer and max id
	UpdatePin        = "pin"        // messages pinned or unpinned; Extra carries peer, local ids and the state
	UpdateFolder     = "folder"     // dialogs moved between folders; Extra carries the peers and their folders
)

// Dialog folders. Telegram has the main list and the archive.
const (
	FolderMain    = 0
	FolderArchive = 1
	// AllFolders asks GetDialogs for the dialogs of every folder.
	AllFolders = -1
)

// ReadResult is the outcome of ReadHistory: the caller's own inbox read plus
// the read-receipts to push to the senders whose messages were read.
type ReadResult struct {
	InboxPts    int // caller's pts for the inbox-read update
	UnreadCount int // caller's remaining unread incoming messages with this peer
	// Receipts go to the senders of the read messages, ordered by user id.
	Receipts []Receipt
}

// Receipt tells a sender that their messages were read.
type Receipt struct {
	UserID int64
	MaxID  int64 // the sender's max outgoing local id that was read
	Pts    int   // the sender's pts for the read-receipt update
}

// EncodeDeleted encodes the local ids of a delete update into an UpdateLogEntry
// Extra payload. DecodeDeleted is its inverse.
func EncodeDeleted(ids []int64) []byte {
	b, _ := json.Marshal(deleteExtra{IDs: ids})
	return b
}

// DecodeDeleted extracts deleted local ids from a delete log entry's Extra.
func DecodeDeleted(extra []byte) []int64 {
	var d deleteExtra

	_ = json.Unmarshal(extra, &d)

	return d.IDs
}

// EncodeRead encodes the (peer, maxID) of a read update into an UpdateLogEntry
// Extra payload. DecodeRead is its inverse.
func EncodeRead(peer, maxID int64) []byte {
	b, _ := json.Marshal(readExtra{Peer: peer, MaxID: maxID})
	return b
}

// DecodeRead extracts (peer, maxID) from a read log entry's Extra.
func DecodeRead(extra []byte) (peer, maxID int64) {
	var r readExtra

	_ = json.Unmarshal(extra, &r)

	return r.Peer, r.MaxID
}

// EncodePinned encodes a pin update (the conversation, the caller's local ids
// and whether they are now pinned) into an UpdateLogEntry Extra payload.
// DecodePinned is its inverse.
func EncodePinned(peer int64, ids []int64, pinned bool) []byte {
	b, _ := json.Marshal(pinExtra{Peer: peer, IDs: ids, Pinned: pinned})
	return b
}

// DecodePinned extracts (peer, ids, pinned) from a pin log entry's Extra.
func DecodePinned(extra []byte) (peer int64, ids []int64, pinned bool) {
	var p pinExtra

	_ = json.Unmarshal(extra, &p)

	return p.Peer, p.IDs, p.Pinned
}

// pinExtra is the Extra payload for a pin update.
type pinExtra struct {
	Peer   int64   `json:"peer"`
	IDs    []int64 `json:"ids"`
	Pinned bool    `json:"pinned"`
}

// EncodeFolders encodes the dialogs of a folder update into an
// UpdateLogEntry Extra payload. DecodeFolders is its inverse.
func EncodeFolders(peers []FolderPeer) []byte {
	b, _ := json.Marshal(folderExtra{Peers: peers})
	return b
}

// DecodeFolders extracts the dialogs and their folders from a folder log
// entry's Extra.
func DecodeFolders(extra []byte) []FolderPeer {
	var f folderExtra

	_ = json.Unmarshal(extra, &f)

	return f.Peers
}

// folderExtra is the Extra payload for a folder update.
type folderExtra struct {
	Peers []FolderPeer `json:"peers"`
}

// deleteExtra is the Extra payload for a delete update.
type deleteExtra struct {
	IDs []int64 `json:"ids"`
}

// readExtra is the Extra payload for a read update.
type readExtra struct {
	Peer  int64 `json:"peer"`
	MaxID int64 `json:"max_id"`
}

// DB is teled's storage port: everything the server persists, behind one
// interface so backends are interchangeable. The PostgreSQL implementation
// lives in internal/db; an in-memory implementation (for tests and embedding
// without a database) lives in github.com/gotd/teled/memory.
//
// All ids are teled account ids. Message ids come in two flavors: a global id
// is the canonical id shared by both participants of a DM, while a local id is
// a participant's own per-account message id (what Telegram clients see).
type DB interface {
	// Ready reports whether the storage is reachable.
	Ready(ctx context.Context) error

	// CreateUser inserts a new human user with the given phone and name.
	CreateUser(ctx context.Context, phone, firstName, lastName string) (User, error)
	// CreateBot inserts a new bot account authenticated by token. username may
	// be empty.
	CreateBot(ctx context.Context, token, username, firstName string) (User, error)
	// CreateOwnedBot creates a bot owned by ownerID, minting its token as
	// "<bot_id>:<secret>" once the id is known, and returns the persisted
	// account with BotToken populated.
	CreateOwnedBot(ctx context.Context, username, firstName string, ownerID int64, secret string) (User, error)
	// SetBotToken replaces a bot's auth token. A missing bot is a no-op.
	SetBotToken(ctx context.Context, botID int64, token string) error
	// BotByToken returns the bot account holding token, if any.
	BotByToken(ctx context.Context, token string) (*User, bool, error)
	// BotsByOwner returns the bots created by ownerID, oldest first.
	BotsByOwner(ctx context.Context, ownerID int64) ([]User, error)
	// UserByID returns a user by id.
	UserByID(ctx context.Context, id int64) (*User, bool, error)
	// UserByPhone returns a user by phone number.
	UserByPhone(ctx context.Context, phone string) (*User, bool, error)
	// UserByUsername returns a user by username.
	UserByUsername(ctx context.Context, username string) (*User, bool, error)
	// SearchUsers returns users whose username (by prefix) or first/last name (by
	// substring) match query case-insensitively, ordered by id, up to limit. An
	// empty query returns no users.
	SearchUsers(ctx context.Context, query string, limit int) ([]User, error)
	// AddContact saves (or updates) contactID in ownerID's contact list under the
	// given names.
	AddContact(ctx context.Context, ownerID, contactID int64, firstName, lastName string) error
	// DeleteContacts removes the given users from ownerID's contact list.
	DeleteContacts(ctx context.Context, ownerID int64, contactIDs []int64) error
	// Contacts returns ownerID's saved contacts, ordered by user id.
	Contacts(ctx context.Context, ownerID int64) ([]Contact, error)
	// SetUsername sets (or, when username is empty, clears) a user's username and
	// returns the updated account. Callers are responsible for enforcing
	// uniqueness; backends may also reject a clash via a constraint error.
	SetUsername(ctx context.Context, userID int64, username string) (User, error)
	// SetProfile updates the provided profile fields (a nil pointer leaves that
	// field unchanged) and returns the updated user.
	SetProfile(ctx context.Context, userID int64, firstName, lastName, about *string) (User, error)
	// UsersByIDs returns the users with the given ids, in arbitrary order.
	UsersByIDs(ctx context.Context, ids []int64) ([]User, error)

	// SavePhoneCode stores (or replaces) a login code for phone under codeHash,
	// valid for ttl.
	SavePhoneCode(ctx context.Context, phone, codeHash, code string, ttl time.Duration) error
	// PhoneCode returns the unexpired code stored for (phone, codeHash).
	PhoneCode(ctx context.Context, phone, codeHash string) (code string, ok bool, err error)

	// BindSession binds an MTProto auth key to a logged-in user.
	BindSession(ctx context.Context, keyID [8]byte, userID int64) error
	// SessionUserID returns the user bound to the given auth key, if any.
	SessionUserID(ctx context.Context, keyID [8]byte) (userID int64, ok bool, err error)
	// Unbind removes the user binding for an auth key (logout).
	Unbind(ctx context.Context, keyID [8]byte) error

	// BindTempAuthKey records that a temporary (PFS) auth key maps to a permanent
	// one (auth.bindTempAuthKey), valid until expiresAt. Requests on the temp key
	// are then resolved to the permanent key for session/user lookup, so the
	// authorization survives temp-key rotation and restarts.
	BindTempAuthKey(ctx context.Context, tempKeyID, permKeyID [8]byte, expiresAt time.Time) error
	// PermAuthKey returns the permanent key a temporary key is bound to, when the
	// binding exists and has not expired.
	PermAuthKey(ctx context.Context, tempKeyID [8]byte) (permKeyID [8]byte, ok bool, err error)

	// SendMessage persists a DM atomically: the canonical message plus a
	// per-account ref (with its own local id and pts) for sender and recipient.
	SendMessage(ctx context.Context, msg Outgoing) (SentMessage, error)
	// GetHistory returns up to limit messages between self and peer, newest
	// first. When offsetID > 0 only messages with a smaller local id return.
	GetHistory(ctx context.Context, self, peer, offsetID int64, limit int) ([]Message, error)
	// GetHistoryAfter returns up to limit messages between self and peer with
	// a local id greater than minID, oldest first.
	GetHistoryAfter(ctx context.Context, self, peer, minID int64, limit int) ([]Message, error)
	// SearchMessages returns the caller's messages with peer whose text matches
	// query (case-insensitive substring), newest first, up to limit. An empty
	// query returns nothing.
	SearchMessages(ctx context.Context, self, peer int64, query string, limit int) ([]Message, error)
	// EditMessage applies edit to a message the caller sent, returning the
	// data needed to emit edit updates to both participants. It returns ErrMessageID when the message
	// does not exist or the caller is not its sender.
	EditMessage(ctx context.Context, self, localID int64, edit MessageEdit) (EditResult, error)
	// DeleteMessages marks the caller's messages (by local id) deleted, for
	// both participants, and allocates a pts covering them to each.
	DeleteMessages(ctx context.Context, self int64, localIDs []int64) (DeleteResult, error)
	// CreateChat creates a basic group of the creator and members.
	CreateChat(ctx context.Context, creatorID int64, title string, memberIDs []int64) (Chat, error)
	// ChatByID returns a basic group with its members.
	ChatByID(ctx context.Context, id int64) (Chat, bool, error)
	// ChatsByIDs returns the basic groups that exist among ids.
	ChatsByIDs(ctx context.Context, ids []int64) ([]Chat, error)
	// AddChatMember adds userID, invited by inviterID. It returns ErrChatID
	// for an unknown chat and ErrChatMember when the user is a member.
	AddChatMember(ctx context.Context, chatID, userID, inviterID int64) (Chat, error)
	// RemoveChatMember removes userID; ErrChatID when not a member.
	RemoveChatMember(ctx context.Context, chatID, userID int64) (Chat, error)
	// EditChatTitle renames a basic group.
	EditChatTitle(ctx context.Context, chatID int64, title string) (Chat, error)
	// CreateChannel creates a broadcast channel or a supergroup with the
	// creator as its only member.
	CreateChannel(ctx context.Context, creatorID int64, title, about string, megagroup bool) (Channel, error)
	// ChannelByID returns a channel.
	ChannelByID(ctx context.Context, id int64) (Channel, bool, error)
	// ChannelsByIDs returns the channels that exist among ids.
	ChannelsByIDs(ctx context.Context, ids []int64) ([]Channel, error)
	// ChannelByUsername returns a public channel.
	ChannelByUsername(ctx context.Context, username string) (Channel, bool, error)
	// EditChannel changes the given fields (nil leaves one as it is); an empty
	// username makes the channel private.
	EditChannel(ctx context.Context, id int64, title, about, username *string) (Channel, error)
	// ChannelMember returns a member of a channel.
	ChannelMember(ctx context.Context, channelID, userID int64) (ChannelMember, bool, error)
	// ChannelMembers returns members by join date, creator first.
	ChannelMembers(ctx context.Context, channelID int64, offset, limit int) ([]ChannelMember, error)
	// JoinChannel adds a member who has read everything sent so far. It
	// returns ErrChannelID for an unknown channel and ErrChatMember when the
	// user is a member.
	JoinChannel(ctx context.Context, channelID, userID, inviterID int64) (ChannelMember, error)
	// LeaveChannel removes a member; ErrNotMember when not one.
	LeaveChannel(ctx context.Context, channelID, userID int64) error
	// ChannelDialogs returns the channels userID is a member of.
	ChannelDialogs(ctx context.Context, userID int64) ([]ChannelDialog, error)
	// SendChannelMessage persists a message with the channel's next id and
	// pts, and marks it read for the sender.
	SendChannelMessage(ctx context.Context, msg ChannelOutgoing) (ChannelSent, error)
	// ChannelHistory returns up to limit messages as self sees them, newest
	// first; with offsetID > 0 only messages with a smaller id. A topicID
	// other than 0 keeps the messages of that forum topic.
	ChannelHistory(ctx context.Context, self, channelID, topicID, offsetID int64, limit int) ([]Message, error)
	// ChannelHistoryAfter returns up to limit messages with an id greater
	// than minID, oldest first; topicID as in ChannelHistory.
	ChannelHistoryAfter(ctx context.Context, self, channelID, topicID, minID int64, limit int) ([]Message, error)
	// SearchChannel returns messages whose text matches query, newest first.
	SearchChannel(ctx context.Context, self, channelID int64, query string, limit int) ([]Message, error)
	// ChannelPinned returns the pinned messages, newest first.
	ChannelPinned(ctx context.Context, self, channelID int64, limit int) ([]Message, error)
	// ChannelMessages returns the messages among ids that exist, in no order.
	ChannelMessages(ctx context.Context, self, channelID int64, ids []int64) ([]Message, error)
	// EditChannelMessage applies an edit and logs it; ErrMessageID when the
	// message does not exist.
	EditChannelMessage(ctx context.Context, channelID, id int64, edit MessageEdit) (ChannelChange, error)
	// DeleteChannelMessages deletes the messages among ids that exist and
	// logs it; a zero PtsCount when none did.
	DeleteChannelMessages(ctx context.Context, channelID int64, ids []int64) (ChannelChange, error)
	// PinChannelMessage pins or unpins a message for every member and logs
	// it; ErrMessageID when the message does not exist.
	PinChannelMessage(ctx context.Context, channelID, id int64, pinned bool) (ChannelChange, error)
	// Vote replaces userID's votes in the poll of a message (by global id),
	// none retracting them; ErrPollClosed when the poll is closed. It
	// returns the other users holding a copy of a message of a private chat
	// or a group, none for a channel.
	Vote(ctx context.Context, globalID, userID int64, options []int) ([]int64, error)
	// ClosePoll closes the poll of a message, returning the other holders
	// as Vote does.
	ClosePoll(ctx context.Context, globalID, userID int64) ([]int64, error)
	// SetChannelReaction sets (or, with an empty emoji, removes) a member's
	// reaction; ErrMessageID when the message does not exist.
	SetChannelReaction(ctx context.Context, channelID, id, userID int64, emoji string) error
	// ReadChannel marks the channel read by a member up to maxID.
	ReadChannel(ctx context.Context, channelID, userID, maxID int64) (ChannelRead, error)
	// SetForum turns a supergroup into a forum or back. Turning it into one
	// creates the General topic, once.
	SetForum(ctx context.Context, channelID int64, forum bool) (Channel, error)
	// CreateTopic posts the topicCreate service message out and starts a
	// topic with its id.
	CreateTopic(ctx context.Context, out ChannelOutgoing, title string, iconColor int) (ChannelSent, error)
	// EditTopic changes the given fields of a topic (nil leaves one as it
	// is); ErrTopicID when there is no such topic.
	EditTopic(ctx context.Context, channelID, topicID int64, title *string, closed *bool) error
	// Topics returns the topics of a forum with self's read state, those
	// with the newest message first.
	Topics(ctx context.Context, self, channelID int64) ([]Topic, error)
	// SetLinkedChat links a broadcast channel with its discussion group, or
	// unlinks it for groupID 0. Both sides point at each other; a previous
	// link of either is undone.
	SetLinkedChat(ctx context.Context, channelID, groupID int64) error
	// Discussions returns the comment threads of posts of a broadcast
	// channel, as self sees them; a post with no copy in the discussion
	// group is left out.
	Discussions(ctx context.Context, self, channelID int64, postIDs []int64) ([]Discussion, error)
	// ReadTopic marks a topic read by a member up to maxID: a forum topic,
	// or the reply thread of a message outside a forum.
	ReadTopic(ctx context.Context, channelID, topicID, userID, maxID int64) (ChannelRead, error)
	// ChannelDifference returns the channel's log entries with pts greater
	// than sincePts (up to limit) and its current pts. Message entries carry
	// the message ids in Extra (EncodeDeleted).
	ChannelDifference(ctx context.Context, channelID int64, sincePts, limit int) ([]UpdateLogEntry, int, error)
	// PinMessage pins (or unpins) the caller's message by local id. Unless
	// oneSide is set, the pin applies to the other participant's copy too. A
	// pts is allocated and logged for everyone the pin applies to. It returns
	// ErrMessageID when the caller has no such message.
	PinMessage(ctx context.Context, self, localID int64, pinned, oneSide bool) (PinResult, error)
	// PinnedMessages returns the caller's pinned messages with peer, newest
	// first, up to limit.
	PinnedMessages(ctx context.Context, self, peer int64, limit int) ([]Message, error)
	// SetReaction sets the caller's reaction to their message (by local id),
	// replacing any earlier one; an empty emoji removes it. It returns
	// ErrMessageID when the caller has no such message.
	SetReaction(ctx context.Context, self, localID int64, emoji string) (ReactionResult, error)
	// MessageByGlobal returns the caller's view of a message by its canonical id.
	MessageByGlobal(ctx context.Context, self, globalID int64) (Message, bool, error)
	// MessageByLocal returns the caller's message by its local id, unless it
	// was deleted.
	MessageByLocal(ctx context.Context, self, localID int64) (Message, bool, error)

	// GetDialogs returns the caller's conversations in a folder (or, with
	// AllFolders, in any), newest activity first.
	GetDialogs(ctx context.Context, self int64, folderID, limit int) ([]Dialog, error)
	// EditPeerFolders moves the caller's dialogs between folders, allocating
	// and logging one pts per dialog, and returns the last pts.
	EditPeerFolders(ctx context.Context, self int64, peers []FolderPeer) (pts int, err error)
	// DialogFolders returns the folder of each of the caller's dialogs that is
	// not in the main list.
	DialogFolders(ctx context.Context, self int64) (map[int64]int, error)

	// SaveDraft stores (or, when text is blank, clears) the caller's draft for a
	// peer and returns its date. A cleared draft returns a zero time.
	SaveDraft(ctx context.Context, userID, peerID int64, text string) (date time.Time, err error)
	// Drafts returns all of the caller's saved drafts, newest first.
	Drafts(ctx context.Context, userID int64) ([]Draft, error)
	// ReadHistory marks the caller's incoming messages from peer up to maxID as
	// read, allocating a pts for the caller's inbox-read event and, when any of
	// the peer's messages were read, a pts for the peer's read-receipt.
	ReadHistory(ctx context.Context, self, peer, maxID int64) (ReadResult, error)

	// GetState returns the caller's current update state.
	GetState(ctx context.Context, self int64) (State, error)
	// GetDifference returns log entries with pts greater than sincePts (up to
	// limit) and the caller's current pts.
	GetDifference(ctx context.Context, self int64, sincePts, limit int) ([]UpdateLogEntry, int, error)

	// SaveFile records uploaded media, generating an access hash and file
	// reference, and returns the populated File.
	SaveFile(ctx context.Context, f File) (File, error)
	// FileByID returns stored media by id.
	FileByID(ctx context.Context, id int64) (File, bool, error)

	// BotFatherState returns the user's pending BotFather flow. A zero-value
	// state (empty Step) and no error means no flow is in progress.
	BotFatherState(ctx context.Context, userID int64) (BotFatherState, error)
	// SetBotFatherState upserts the user's pending BotFather flow.
	SetBotFatherState(ctx context.Context, userID int64, s BotFatherState) error
	// ClearBotFatherState ends any pending BotFather flow for the user.
	ClearBotFatherState(ctx context.Context, userID int64) error

	// SetBotCommands replaces the command list a bot publishes for the given
	// scope and language. A nil commands slice stores an empty list (distinct
	// from having no row, which ResetBotCommands produces).
	SetBotCommands(ctx context.Context, botUserID int64, scope, langCode string, commands []BotCommand) error
	// BotCommands returns the command list published for the given scope and
	// language. A missing row yields an empty slice and no error.
	BotCommands(ctx context.Context, botUserID int64, scope, langCode string) ([]BotCommand, error)
	// ResetBotCommands removes the command list for the given scope and
	// language, restoring the bot's default (empty) commands there.
	ResetBotCommands(ctx context.Context, botUserID int64, scope, langCode string) error
}
