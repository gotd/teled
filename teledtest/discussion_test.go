package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled/teledtest"
)

// post returns a message of a channel by id from a list.
func postByID(t *testing.T, r tg.MessagesMessagesClass, id int) *tg.Message {
	t.Helper()

	for _, m := range r.(*tg.MessagesChannelMessages).Messages {
		if m.GetID() == id {
			return m.(*tg.Message)
		}
	}

	require.Failf(t, "no message", "id %d", id)

	return nil
}

func TestDiscussion(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, _, bobaUser := dm(ctx, t, srv, 0)
		bobaPush := listen(ctx, t, srv, boba)
		bibaPush := listen(ctx, t, srv, biba)

		news := createChannel(ctx, t, srv, biba, "Новости", false)
		group := createChannel(ctx, t, srv, biba, "Обсуждение", true)
		newsPeer, groupPeer := inputPeerChannel(news), inputPeerChannel(group)
		bobaIn := []tg.InputUserClass{&tg.InputUser{UserID: bobaUser.ID, AccessHash: bobaUser.AccessHash}}

		var post, root int

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			for _, ch := range []*tg.Channel{news, group} {
				_, err := api.ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{Channel: inputChannel(ch), Users: bobaIn})
				require.NoError(t, err)
			}

			groups, err := api.ChannelsGetGroupsForDiscussion(ctx)
			require.NoError(t, err)
			require.Len(t, groups.(*tg.MessagesChats).Chats, 1)

			ok, err := api.ChannelsSetDiscussionGroup(ctx, &tg.ChannelsSetDiscussionGroupRequest{
				Broadcast: inputChannel(news), Group: inputChannel(group),
			})
			require.NoError(t, err)
			require.True(t, ok)

			full, err := api.ChannelsGetFullChannel(ctx, inputChannel(news))
			require.NoError(t, err)

			linked, ok := full.FullChat.(*tg.ChannelFull).GetLinkedChatID()
			require.True(t, ok)
			require.Equal(t, group.ID, linked)

			for _, c := range full.Chats {
				require.True(t, c.(*tg.Channel).HasLink)
			}

			// A post gets a comment thread in the group.
			res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: newsPeer, Message: "пост", RandomID: 1})
			require.NoError(t, err)

			post = sentID(t, res)
			replies, ok := res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message).GetReplies()
			require.True(t, ok)
			require.True(t, replies.Comments)
			require.Zero(t, replies.Replies)
			require.Equal(t, group.ID, replies.ChannelID)

			return nil
		}))

		// Boba gets the copy in the group, sent by the channel.
		var copied *tg.Message

		for copied == nil {
			u := next[*tg.UpdateNewChannelMessage](t, bobaPush)
			if m, ok := u.Message.(*tg.Message); ok && m.PeerID.(*tg.PeerChannel).ChannelID == group.ID {
				copied = m
			}
		}

		require.Equal(t, "пост", copied.Message)
		require.Equal(t, &tg.PeerChannel{ChannelID: news.ID}, copied.FromID)
		require.Equal(t, post, copied.FwdFrom.ChannelPost)
		root = copied.ID

		var comment int

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			_, err := api.ChannelsSetDiscussionGroup(ctx, &tg.ChannelsSetDiscussionGroupRequest{
				Broadcast: inputChannel(news), Group: &tg.InputChannelEmpty{},
			})
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			d, err := api.MessagesGetDiscussionMessage(ctx, &tg.MessagesGetDiscussionMessageRequest{Peer: newsPeer, MsgID: post})
			require.NoError(t, err)
			require.Len(t, d.Messages, 1)
			require.Equal(t, root, d.Messages[0].GetID())
			require.Zero(t, d.MaxID)

			// The difference carries the post's comment thread too.
			diff := channelDifference(ctx, t, api, news, 0).(*tg.UpdatesChannelDifference)

			var found bool

			for _, m := range diff.NewMessages {
				if m.GetID() == post {
					_, found = m.(*tg.Message).GetReplies()
				}
			}

			require.True(t, found)

			res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: groupPeer, Message: "первый", RandomID: 2, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: root},
			})
			require.NoError(t, err)

			comment = sentID(t, res)
			r := res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message).ReplyTo.(*tg.MessageReplyHeader)
			require.Equal(t, root, r.ReplyToMsgID)
			require.Zero(t, r.ReplyToTopID)
			require.False(t, r.ForumTopic)

			// A reply to a comment stays in the post's thread.
			res, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: groupPeer, Message: "второй", RandomID: 3, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: comment},
			})
			require.NoError(t, err)

			r = res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message).ReplyTo.(*tg.MessageReplyHeader)
			require.Equal(t, comment, r.ReplyToMsgID)
			require.Equal(t, root, r.ReplyToTopID)

			return nil
		}))

		last := comment + 1

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: newsPeer, Limit: 10})
			require.NoError(t, err)

			replies, ok := postByID(t, h, post).GetReplies()
			require.True(t, ok)
			require.Equal(t, 2, replies.Replies)
			require.Equal(t, last, replies.MaxID)
			require.Equal(t, root, replies.ReadMaxID)

			for _, peer := range []struct {
				in tg.InputPeerClass
				id int
			}{{newsPeer, post}, {groupPeer, root}} {
				r, err := api.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{Peer: peer.in, MsgID: peer.id, Limit: 10})
				require.NoError(t, err)
				require.Equal(t, []int{last, comment}, messageIDs(t, r))
			}

			d, err := api.MessagesGetDiscussionMessage(ctx, &tg.MessagesGetDiscussionMessageRequest{Peer: newsPeer, MsgID: post})
			require.NoError(t, err)
			require.Equal(t, last, d.MaxID)
			require.Equal(t, 2, d.UnreadCount)

			ok, err = api.MessagesReadDiscussion(ctx, &tg.MessagesReadDiscussionRequest{Peer: newsPeer, MsgID: post, ReadMaxID: last})
			require.NoError(t, err)
			require.True(t, ok)

			h, err = api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: newsPeer, Limit: 10})
			require.NoError(t, err)

			replies, _ = postByID(t, h, post).GetReplies()
			require.Equal(t, last, replies.ReadMaxID)

			ok, err = api.ChannelsSetDiscussionGroup(ctx, &tg.ChannelsSetDiscussionGroupRequest{
				Broadcast: inputChannel(news), Group: &tg.InputChannelEmpty{},
			})
			require.NoError(t, err)
			require.True(t, ok)

			full, err := api.ChannelsGetFullChannel(ctx, inputChannel(news))
			require.NoError(t, err)

			_, linked := full.FullChat.(*tg.ChannelFull).GetLinkedChatID()
			require.False(t, linked)

			return nil
		}))

		inbox := next[*tg.UpdateReadChannelDiscussionInbox](t, bibaPush)
		require.Equal(t, news.ID, inbox.BroadcastID)
		require.Equal(t, post, inbox.BroadcastPost)

		read := next[*tg.UpdateReadChannelDiscussionOutbox](t, bobaPush)
		require.Equal(t, &tg.UpdateReadChannelDiscussionOutbox{ChannelID: group.ID, TopMsgID: root, ReadMaxID: last}, read)
	})
}
