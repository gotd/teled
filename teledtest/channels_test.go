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

// createChannel creates a channel as the account of storage.
func createChannel(ctx context.Context, t *testing.T, srv *teledtest.Server, storage *session.StorageMemory, title string, megagroup bool) *tg.Channel {
	t.Helper()

	var ch *tg.Channel

	require.NoError(t, srv.Run(ctx, storage, func(api *tg.Client) error {
		res, err := api.ChannelsCreateChannel(ctx, &tg.ChannelsCreateChannelRequest{
			Title: title, About: "about " + title, Megagroup: megagroup, Broadcast: !megagroup,
		})
		if err != nil {
			return err
		}

		u := res.(*tg.Updates)
		require.Len(t, u.Chats, 1)

		ch = u.Chats[0].(*tg.Channel)
		require.True(t, ch.Creator)
		require.Equal(t, megagroup, ch.Megagroup)
		require.Equal(t, !megagroup, ch.Broadcast)

		var created *tg.UpdateNewChannelMessage

		for _, upd := range u.Updates {
			if m, ok := upd.(*tg.UpdateNewChannelMessage); ok {
				created = m
			}
		}

		require.NotNil(t, created)
		require.Equal(t, &tg.MessageActionChannelCreate{Title: title}, serviceAction(t, created.Message))

		return nil
	}))

	return ch
}

func inputChannel(ch *tg.Channel) *tg.InputChannel {
	return &tg.InputChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
}

func inputPeerChannel(ch *tg.Channel) *tg.InputPeerChannel {
	return &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash}
}

// channelDifference returns the difference of a channel since pts.
func channelDifference(ctx context.Context, t *testing.T, api *tg.Client, ch *tg.Channel, pts int) tg.UpdatesChannelDifferenceClass {
	t.Helper()

	diff, err := api.UpdatesGetChannelDifference(ctx, &tg.UpdatesGetChannelDifferenceRequest{
		Channel: inputChannel(ch), Filter: &tg.ChannelMessagesFilterEmpty{}, Pts: pts, Limit: 100,
	})
	require.NoError(t, err)

	return diff
}

func TestSupergroup(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, _, bobaUser := dm(ctx, t, srv, 0)
		bobaPush := listen(ctx, t, srv, boba)
		bibaPush := listen(ctx, t, srv, biba)

		ch := createChannel(ctx, t, srv, biba, "Чат", true)
		peer := inputPeerChannel(ch)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{
				Channel: inputChannel(ch),
				Users:   []tg.InputUserClass{&tg.InputUser{UserID: bobaUser.ID, AccessHash: bobaUser.AccessHash}},
			})

			return err
		}))

		// Boba learns about the channel and gets the service message.
		require.Equal(t, ch.ID, next[*tg.UpdateChannel](t, bobaPush).ChannelID)

		added := next[*tg.UpdateNewChannelMessage](t, bobaPush)
		require.Equal(t, &tg.MessageActionChatAddUser{Users: []int64{bobaUser.ID}}, serviceAction(t, added.Message))
		require.Equal(t, 2, added.Pts)

		var bobaMsg int

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			// The channel is in Boba's dialogs, read up to his joining.
			r, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 10})
			require.NoError(t, err)

			d := r.(*tg.MessagesDialogs)
			require.Len(t, d.Dialogs, 1)

			dl := d.Dialogs[0].(*tg.Dialog)
			require.Equal(t, &tg.PeerChannel{ChannelID: ch.ID}, dl.Peer)
			require.Equal(t, 2, dl.Pts)
			require.Equal(t, 1, dl.UnreadCount) // the service message about him
			require.False(t, d.Chats[0].(*tg.Channel).Left)

			res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: "я в чате", RandomID: 1})
			require.NoError(t, err)

			bobaMsg = res.(*tg.Updates).Updates[0].(*tg.UpdateMessageID).ID
			require.Equal(t, 3, bobaMsg)

			// A supergroup shows all its history to a new member.
			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 10})
			require.NoError(t, err)

			hist := h.(*tg.MessagesChannelMessages)
			require.Equal(t, 3, hist.Pts)
			require.Len(t, hist.Messages, 3)
			require.True(t, hist.Messages[0].(*tg.Message).Out)

			return nil
		}))

		hi := next[*tg.UpdateNewChannelMessage](t, bibaPush)
		msg := hi.Message.(*tg.Message)
		require.Equal(t, "я в чате", msg.Message)
		require.Equal(t, &tg.PeerChannel{ChannelID: ch.ID}, msg.PeerID)
		require.Equal(t, &tg.PeerUser{UserID: bobaUser.ID}, msg.FromID)
		require.False(t, msg.Out)
		require.Equal(t, 3, hi.Pts)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			// Biba reads it: Boba sees his message read.
			_, err := api.ChannelsReadHistory(ctx, &tg.ChannelsReadHistoryRequest{Channel: inputChannel(ch), MaxID: bobaMsg})
			require.NoError(t, err)

			// Biba pins it and reacts to it.
			_, err = api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{Peer: peer, ID: bobaMsg})
			require.NoError(t, err)

			_, err = react(ctx, api, peer, bobaMsg, "👍")
			require.NoError(t, err)

			// Biba cannot edit Boba's message.
			_, err = api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{Peer: peer, ID: bobaMsg, Message: "нет"})
			require.True(t, tgerr.Is(err, "MESSAGE_AUTHOR_REQUIRED"), "%v", err)

			return nil
		}))

		require.Equal(t, bobaMsg, next[*tg.UpdateReadChannelOutbox](t, bobaPush).MaxID)
		pin := next[*tg.UpdatePinnedChannelMessages](t, bobaPush)
		require.Equal(t, []int{bobaMsg}, pin.Messages)
		require.True(t, pin.Pinned)
		require.Equal(t, &tg.PeerChannel{ChannelID: ch.ID}, next[*tg.UpdateMessageReactions](t, bobaPush).Peer)

		var bibaMsg int

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			_, err := api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{Peer: peer, ID: bobaMsg, Message: "я тут"})
			require.NoError(t, err)

			_, err = api.MessagesSetTyping(ctx, &tg.MessagesSetTypingRequest{Peer: peer, Action: &tg.SendMessageTypingAction{}})

			return err
		}))

		edit := next[*tg.UpdateEditChannelMessage](t, bibaPush)
		require.Equal(t, "я тут", edit.Message.(*tg.Message).Message)
		require.Equal(t, bobaUser.ID, next[*tg.UpdateChannelUserTyping](t, bibaPush).FromID.(*tg.PeerUser).UserID)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: "от Бибы", RandomID: 2})
			require.NoError(t, err)

			bibaMsg = res.(*tg.Updates).Updates[0].(*tg.UpdateMessageID).ID

			return nil
		}))

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			// A member deletes only his own messages.
			_, err := api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{Channel: inputChannel(ch), ID: []int{bibaMsg}})
			require.True(t, tgerr.Is(err, "MESSAGE_DELETE_FORBIDDEN"), "%v", err)

			_, err = api.ChannelsDeleteMessages(ctx, &tg.ChannelsDeleteMessagesRequest{Channel: inputChannel(ch), ID: []int{bobaMsg}})
			require.NoError(t, err)

			// The difference from the start replays the channel.
			diff := channelDifference(ctx, t, api, ch, 0).(*tg.UpdatesChannelDifference)
			require.True(t, diff.Final)
			require.Len(t, diff.NewMessages, 3) // create, add, Biba's; Boba's is deleted
			require.NotEmpty(t, diff.OtherUpdates)
			require.Len(t, diff.Chats, 1)

			empty := channelDifference(ctx, t, api, ch, diff.Pts).(*tg.UpdatesChannelDifferenceEmpty)
			require.Equal(t, diff.Pts, empty.Pts)

			members, err := api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
				Channel: inputChannel(ch), Filter: &tg.ChannelParticipantsRecent{}, Limit: 10,
			})
			require.NoError(t, err)

			parts := members.(*tg.ChannelsChannelParticipants)
			require.Equal(t, 2, parts.Count)
			require.IsType(t, &tg.ChannelParticipantCreator{}, parts.Participants[0])
			require.IsType(t, &tg.ChannelParticipantSelf{}, parts.Participants[1])

			// Boba leaves: the channel stays known, but left.
			_, err = api.ChannelsLeaveChannel(ctx, inputChannel(ch))
			require.NoError(t, err)

			chats, err := api.ChannelsGetChannels(ctx, []tg.InputChannelClass{inputChannel(ch)})
			require.NoError(t, err)
			require.IsType(t, &tg.ChannelForbidden{}, chats.GetChats()[0])

			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: "ещё", RandomID: 3})
			require.True(t, tgerr.Is(err, "CHAT_WRITE_FORBIDDEN"), "%v", err)

			return nil
		}))

		deleted := next[*tg.UpdateDeleteChannelMessages](t, bibaPush)
		require.Equal(t, []int{bobaMsg}, deleted.Messages)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.ChannelsLeaveChannel(ctx, inputChannel(ch))
			require.True(t, tgerr.Is(err, "CHANNEL_CREATOR_LEAVE"), "%v", err)

			return nil
		}))
	})
}

func TestBroadcastChannel(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, _, _ := dm(ctx, t, srv, 0)
		ch := createChannel(ctx, t, srv, biba, "Новости", false)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			ok, err := api.ChannelsUpdateUsername(ctx, &tg.ChannelsUpdateUsernameRequest{Channel: inputChannel(ch), Username: "biba_news"})
			require.NoError(t, err)
			require.True(t, ok)

			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputPeerChannel(ch), Message: "первый пост", RandomID: 1,
			})

			return err
		}))

		bobaPush := listen(ctx, t, srv, boba)

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			// Boba finds the public channel and reads it before joining.
			r, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: "biba_news"})
			require.NoError(t, err)

			found := r.Chats[0].(*tg.Channel)
			require.True(t, found.Left)
			require.True(t, found.Broadcast)

			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: inputPeerChannel(found), Limit: 10})
			require.NoError(t, err)

			post := h.(*tg.MessagesChannelMessages).Messages[0].(*tg.Message)
			require.Equal(t, "первый пост", post.Message)
			require.True(t, post.Post)
			require.Nil(t, post.FromID)

			_, err = api.ChannelsJoinChannel(ctx, &tg.ChannelsJoinChannelRequest{Channel: inputChannel(found)})
			require.NoError(t, err)

			// Subscribers do not post.
			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputPeerChannel(found), Message: "можно?", RandomID: 2,
			})
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			_, err = api.ChannelsGetParticipants(ctx, &tg.ChannelsGetParticipantsRequest{
				Channel: inputChannel(found), Filter: &tg.ChannelParticipantsRecent{}, Limit: 10,
			})
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			return nil
		}))

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputPeerChannel(ch), Message: "второй пост", RandomID: 3,
			})

			return err
		}))

		post := next[*tg.UpdateNewChannelMessage](t, bobaPush).Message.(*tg.Message)
		require.Equal(t, "второй пост", post.Message)
		require.True(t, post.Post)

		// A private channel is closed to those outside.
		kesha := &session.StorageMemory{}
		_, err := srv.SignUp(ctx, kesha, "+15550005555", "Кеша")
		require.NoError(t, err)

		secret := createChannel(ctx, t, srv, biba, "Тайное", false)

		require.NoError(t, srv.Run(ctx, kesha, func(api *tg.Client) error {
			_, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: inputPeerChannel(secret), Limit: 10})
			require.True(t, tgerr.Is(err, "CHANNEL_PRIVATE"), "%v", err)

			_, err = api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
				Peer: &tg.InputPeerChannel{ChannelID: secret.ID, AccessHash: secret.AccessHash + 1}, Limit: 10,
			})
			require.True(t, tgerr.Is(err, "CHANNEL_INVALID"), "%v", err)

			return nil
		}))
	})
}
