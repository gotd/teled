package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled/teledtest"
)

// createChat creates a group as the account of storage and returns its id.
func createChat(ctx context.Context, t *testing.T, srv *teledtest.Server, storage *session.StorageMemory, title string, users ...*tg.User) int64 {
	t.Helper()

	var chatID int64

	require.NoError(t, srv.Run(ctx, storage, func(api *tg.Client) error {
		in := make([]tg.InputUserClass, 0, len(users))
		for _, u := range users {
			in = append(in, &tg.InputUser{UserID: u.ID, AccessHash: u.AccessHash})
		}

		res, err := api.MessagesCreateChat(ctx, &tg.MessagesCreateChatRequest{Users: in, Title: title})
		if err != nil {
			return err
		}

		u, ok := res.Updates.(*tg.Updates)
		require.True(t, ok, "%T", res.Updates)
		require.Len(t, u.Chats, 1)

		chat, ok := u.Chats[0].(*tg.Chat)
		require.True(t, ok, "%T", u.Chats[0])
		require.True(t, chat.Creator)
		require.Equal(t, title, chat.Title)
		require.Equal(t, len(users)+1, chat.ParticipantsCount)

		chatID = chat.ID

		return nil
	}))

	return chatID
}

// serviceAction returns the action of a service message.
func serviceAction(t *testing.T, m tg.MessageClass) tg.MessageActionClass {
	t.Helper()

	s, ok := m.(*tg.MessageService)
	require.True(t, ok, "%T", m)

	return s.Action
}

func TestBasicGroup(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, bibaUser, bobaUser := dm(ctx, t, srv, 0)
		kesha := &session.StorageMemory{}
		keshaUser, err := srv.SignUp(ctx, kesha, "+15550005555", "Кеша")
		require.NoError(t, err)

		bobaState := getState(ctx, t, srv, boba)
		bobaPush := listen(ctx, t, srv, boba)

		chatID := createChat(ctx, t, srv, biba, "Друзья", bobaUser)
		peer := &tg.InputPeerChat{ChatID: chatID}

		// Boba gets the "created the group" service message.
		created := next[*tg.UpdateNewMessage](t, bobaPush)
		require.Equal(t, &tg.PeerChat{ChatID: chatID}, created.Message.(*tg.MessageService).PeerID)
		require.Equal(t, &tg.MessageActionChatCreate{
			Title: "Друзья", Users: []int64{bibaUser.ID, bobaUser.ID},
		}, serviceAction(t, created.Message))

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "привет всем", RandomID: 1,
			})

			return err
		}))

		hi := next[*tg.UpdateNewMessage](t, bobaPush)
		msg, ok := hi.Message.(*tg.Message)
		require.True(t, ok, "%T", hi.Message)
		require.Equal(t, "привет всем", msg.Message)
		require.Equal(t, &tg.PeerChat{ChatID: chatID}, msg.PeerID)
		require.Equal(t, &tg.PeerUser{UserID: bibaUser.ID}, msg.FromID)
		require.False(t, msg.Out)

		bibaPush := listen(ctx, t, srv, biba)

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			// The group is in Boba's dialogs, unread.
			r, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
				OffsetPeer: &tg.InputPeerEmpty{}, Limit: 10,
			})
			require.NoError(t, err)

			d := r.(*tg.MessagesDialogs)
			require.Len(t, d.Dialogs, 1)
			require.Equal(t, &tg.PeerChat{ChatID: chatID}, d.Dialogs[0].(*tg.Dialog).Peer)
			require.Equal(t, 2, d.Dialogs[0].(*tg.Dialog).UnreadCount)
			require.Len(t, d.Chats, 1)
			require.Equal(t, "Друзья", d.Chats[0].(*tg.Chat).Title)

			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 10})
			require.NoError(t, err)

			hist := h.(*tg.MessagesMessages)
			require.Len(t, hist.Messages, 2)
			require.Len(t, hist.Chats, 1)

			// Boba reads the group: Biba sees her messages read.
			_, err = api.MessagesReadHistory(ctx, &tg.MessagesReadHistoryRequest{Peer: peer, MaxID: msg.ID})
			require.NoError(t, err)

			// Boba reacts to Biba's message.
			_, err = react(ctx, api, peer, msg.ID, "👍")
			require.NoError(t, err)

			// A draft and the archive work for a group too.
			_, err = api.MessagesSaveDraft(ctx, &tg.MessagesSaveDraftRequest{Peer: peer, Message: "черновик"})
			require.NoError(t, err)

			_, err = api.FoldersEditPeerFolders(ctx, []tg.InputFolderPeer{{Peer: peer, FolderID: 1}})
			require.NoError(t, err)
			require.Equal(t, map[int64]int{-chatID: 1}, folders(ctx, t, api, 1))

			req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 10}
			req.SetFolderID(1)
			r, err = api.MessagesGetDialogs(ctx, req)
			require.NoError(t, err)

			draft := r.(*tg.MessagesDialogs).Dialogs[0].(*tg.Dialog).Draft.(*tg.DraftMessage)
			require.Equal(t, "черновик", draft.Message)

			// Only the creator or the inviter removes others.
			_, err = api.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{
				ChatID: chatID, UserID: &tg.InputUser{UserID: bibaUser.ID, AccessHash: bibaUser.AccessHash},
			})
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			return nil
		}))

		read := next[*tg.UpdateReadHistoryOutbox](t, bibaPush)
		require.Equal(t, &tg.PeerChat{ChatID: chatID}, read.Peer)

		reaction := next[*tg.UpdateMessageReactions](t, bibaPush)
		require.Equal(t, &tg.PeerChat{ChatID: chatID}, reaction.Peer)

		// Biba adds Kesha and renames the group.
		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.MessagesAddChatUser(ctx, &tg.MessagesAddChatUserRequest{
				ChatID: chatID, UserID: &tg.InputUser{UserID: keshaUser.ID, AccessHash: keshaUser.AccessHash},
			})
			require.NoError(t, err)

			_, err = api.MessagesAddChatUser(ctx, &tg.MessagesAddChatUserRequest{
				ChatID: chatID, UserID: &tg.InputUser{UserID: keshaUser.ID, AccessHash: keshaUser.AccessHash},
			})
			require.True(t, tgerr.Is(err, "USER_ALREADY_PARTICIPANT"), "%v", err)

			_, err = api.MessagesEditChatTitle(ctx, &tg.MessagesEditChatTitleRequest{ChatID: chatID, Title: "Трое"})
			require.NoError(t, err)

			full, err := api.MessagesGetFullChat(ctx, chatID)
			require.NoError(t, err)

			parts := full.FullChat.(*tg.ChatFull).Participants.(*tg.ChatParticipants)
			require.Len(t, parts.Participants, 3)
			require.IsType(t, &tg.ChatParticipantCreator{}, parts.Participants[0])
			require.Len(t, full.Users, 3)

			return nil
		}))

		// Kesha sees the group from the moment he was added, then leaves.
		require.NoError(t, srv.Run(ctx, kesha, func(api *tg.Client) error {
			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 10})
			require.NoError(t, err)

			hist := h.(*tg.MessagesMessages)
			require.Len(t, hist.Messages, 2)
			require.Equal(t, &tg.MessageActionChatEditTitle{Title: "Трое"}, serviceAction(t, hist.Messages[0]))
			require.Equal(t, &tg.MessageActionChatAddUser{Users: []int64{keshaUser.ID}}, serviceAction(t, hist.Messages[1]))

			_, err = api.MessagesDeleteChatUser(ctx, &tg.MessagesDeleteChatUserRequest{
				ChatID: chatID, UserID: &tg.InputUserSelf{},
			})
			require.NoError(t, err)

			chats, err := api.MessagesGetChats(ctx, []int64{chatID})
			require.NoError(t, err)
			require.IsType(t, &tg.ChatForbidden{}, chats.GetChats()[0])

			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "я тут", RandomID: 2,
			})
			require.True(t, tgerr.Is(err, "CHAT_WRITE_FORBIDDEN"), "%v", err)

			return nil
		}))

		// Boba catches up through getDifference, with the group.
		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			diff, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{
				Pts: bobaState.Pts, Date: bobaState.Date,
			})
			require.NoError(t, err)

			d, ok := diff.(*tg.UpdatesDifference)
			require.True(t, ok, "%T", diff)
			require.Len(t, d.NewMessages, 5) // create, hi, add, title, leave
			require.Len(t, d.Chats, 1)
			require.Equal(t, "Трое", d.Chats[0].(*tg.Chat).Title)
			require.Equal(t, 2, d.Chats[0].(*tg.Chat).ParticipantsCount)

			return nil
		}))
	})
}
