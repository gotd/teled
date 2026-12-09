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

// sentID returns the id of the message a send created.
func sentID(t *testing.T, res tg.UpdatesClass) int {
	t.Helper()

	return res.(*tg.Updates).Updates[0].(*tg.UpdateMessageID).ID
}

// topicsByID lists the topics of a forum by id.
func topicsByID(
	ctx context.Context, t *testing.T, api *tg.Client, peer tg.InputPeerClass,
) (res *tg.MessagesForumTopics, byID map[int]*tg.ForumTopic) {
	t.Helper()

	res, err := api.MessagesGetForumTopics(ctx, &tg.MessagesGetForumTopicsRequest{Peer: peer, Limit: 10})
	require.NoError(t, err)

	byID = map[int]*tg.ForumTopic{}
	for _, tp := range res.Topics {
		byID[tp.(*tg.ForumTopic).ID] = tp.(*tg.ForumTopic)
	}

	return res, byID
}

func messageIDs(t *testing.T, r tg.MessagesMessagesClass) []int {
	t.Helper()

	var ids []int
	for _, m := range r.(*tg.MessagesChannelMessages).Messages {
		ids = append(ids, m.GetID())
	}

	return ids
}

func TestForumTopics(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, _, bobaUser := dm(ctx, t, srv, 0)
		bobaPush := listen(ctx, t, srv, boba)
		bibaPush := listen(ctx, t, srv, biba)

		ch := createChannel(ctx, t, srv, biba, "Форум", true)
		peer := inputPeerChannel(ch)

		const topic = 3 // the id of the topicCreate message

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{
				Channel: inputChannel(ch),
				Users:   []tg.InputUserClass{&tg.InputUser{UserID: bobaUser.ID, AccessHash: bobaUser.AccessHash}},
			})
			require.NoError(t, err)

			_, err = api.MessagesGetForumTopics(ctx, &tg.MessagesGetForumTopicsRequest{Peer: peer, Limit: 10})
			require.True(t, tgerr.Is(err, "CHANNEL_FORUM_MISSING"), "%v", err)

			res, err := api.ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: inputChannel(ch), Enabled: true})
			require.NoError(t, err)
			require.True(t, res.(*tg.Updates).Chats[0].(*tg.Channel).Forum)

			_, err = api.ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: inputChannel(ch), Enabled: true})
			require.True(t, tgerr.Is(err, "CHAT_NOT_MODIFIED"), "%v", err)

			res, err = api.MessagesCreateForumTopic(ctx, &tg.MessagesCreateForumTopicRequest{
				Peer: peer, Title: "Музыка", IconColor: 0x6FB9F0, RandomID: 7,
			})
			require.NoError(t, err)
			require.Equal(t, topic, sentID(t, res))

			created := res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.MessageService)
			require.Equal(t, &tg.MessageActionTopicCreate{Title: "Музыка", IconColor: 0x6FB9F0}, created.Action)
			require.Nil(t, created.ReplyTo)

			return nil
		}))

		// Boba sees the forum and the new topic.
		next[*tg.UpdateNewChannelMessage](t, bobaPush) // he was added
		require.True(t, next[*tg.UpdateChannel](t, bobaPush).ChannelID == ch.ID)
		require.Equal(t, topic, next[*tg.UpdateNewChannelMessage](t, bobaPush).Message.GetID())

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			_, err := api.ChannelsToggleForum(ctx, &tg.ChannelsToggleForumRequest{Channel: inputChannel(ch), Enabled: false})
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			// A message to the topic replies to its first message.
			res, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "привет", RandomID: 1, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: topic},
			})
			require.NoError(t, err)
			require.Equal(t, 4, sentID(t, res))

			sent := res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message)
			reply := sent.ReplyTo.(*tg.MessageReplyHeader)
			require.True(t, reply.ForumTopic)
			require.Equal(t, topic, reply.ReplyToMsgID)
			require.Zero(t, reply.ReplyToTopID)

			// No reply: the General topic.
			res, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{Peer: peer, Message: "в общий", RandomID: 2})
			require.NoError(t, err)
			require.Equal(t, 5, sentID(t, res))
			require.Nil(t, res.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message).ReplyTo)

			_, err = api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "мимо", RandomID: 3, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: 4, TopMsgID: 99},
			})
			require.True(t, tgerr.Is(err, "TOPIC_ID_INVALID"), "%v", err)

			return nil
		}))

		require.Equal(t, 4, next[*tg.UpdateNewChannelMessage](t, bibaPush).Message.GetID())

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			res, byID := topicsByID(ctx, t, api, peer)
			require.Equal(t, 2, res.Count)
			require.Len(t, res.Messages, 2)
			require.Equal(t, 1, res.Topics[0].(*tg.ForumTopic).ID) // General has the newest message
			require.Equal(t, "General", byID[1].Title)
			require.Equal(t, 5, byID[1].TopMessage)
			require.Equal(t, 1, byID[1].UnreadCount)
			require.Equal(t, "Музыка", byID[topic].Title)
			require.True(t, byID[topic].My)
			require.Equal(t, 4, byID[topic].TopMessage)
			require.Equal(t, 1, byID[topic].UnreadCount)

			ok, err := api.MessagesReadDiscussion(ctx, &tg.MessagesReadDiscussionRequest{Peer: peer, MsgID: topic, ReadMaxID: 4})
			require.NoError(t, err)
			require.True(t, ok)

			// A reply inside the topic names both the message and the topic.
			sent, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "и тебе", RandomID: 4, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: 4},
			})
			require.NoError(t, err)
			require.Equal(t, 6, sentID(t, sent))

			reply := sent.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.Message).ReplyTo.(*tg.MessageReplyHeader)
			require.True(t, reply.ForumTopic)
			require.Equal(t, 4, reply.ReplyToMsgID)
			require.Equal(t, topic, reply.ReplyToTopID)

			h, err := api.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{Peer: peer, MsgID: topic, Limit: 10})
			require.NoError(t, err)
			require.Equal(t, []int{6, 4, 3}, messageIDs(t, h))

			h, err = api.MessagesGetReplies(ctx, &tg.MessagesGetRepliesRequest{Peer: peer, MsgID: 1, Limit: 10})
			require.NoError(t, err)
			require.Equal(t, []int{5, 2, 1}, messageIDs(t, h))

			// The whole history still has every message.
			all, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 10})
			require.NoError(t, err)
			require.Equal(t, []int{6, 5, 4, 3, 2, 1}, messageIDs(t, all))

			_, byID = topicsByID(ctx, t, api, peer)
			require.Zero(t, byID[topic].UnreadCount)
			require.Equal(t, 6, byID[topic].ReadInboxMaxID)
			require.Equal(t, 1, byID[1].UnreadCount)

			// The dialog counts the unread messages of every topic.
			d, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 10})
			require.NoError(t, err)

			for _, dl := range d.(*tg.MessagesDialogs).Dialogs {
				if _, ok := dl.(*tg.Dialog).Peer.(*tg.PeerChannel); ok {
					require.Equal(t, 1, dl.(*tg.Dialog).UnreadCount)
				}
			}

			_, err = api.MessagesEditForumTopic(ctx, &tg.MessagesEditForumTopicRequest{Peer: peer, TopicID: topic})
			require.True(t, tgerr.Is(err, "TOPIC_NOT_MODIFIED"), "%v", err)

			edit := &tg.MessagesEditForumTopicRequest{Peer: peer, TopicID: topic}
			edit.SetClosed(true)
			edit.SetTitle("Музыка 🎵")

			res2, err := api.MessagesEditForumTopic(ctx, edit)
			require.NoError(t, err)

			s := res2.(*tg.Updates).Updates[1].(*tg.UpdateNewChannelMessage).Message.(*tg.MessageService)
			require.Equal(t, topic, s.ReplyTo.(*tg.MessageReplyHeader).ReplyToMsgID)

			want := &tg.MessageActionTopicEdit{}
			want.SetTitle("Музыка 🎵")
			want.SetClosed(true)
			require.Equal(t, want, s.Action)

			return nil
		}))

		read := next[*tg.UpdateReadChannelDiscussionOutbox](t, bobaPush)
		require.Equal(t, &tg.UpdateReadChannelDiscussionOutbox{ChannelID: ch.ID, TopMsgID: topic, ReadMaxID: 4}, read)

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: peer, Message: "закрыто?", RandomID: 5, ReplyTo: &tg.InputReplyToMessage{ReplyToMsgID: topic},
			})
			require.True(t, tgerr.Is(err, "TOPIC_CLOSED"), "%v", err)

			reopen := &tg.MessagesEditForumTopicRequest{Peer: peer, TopicID: topic}
			reopen.SetClosed(false)

			_, err = api.MessagesEditForumTopic(ctx, reopen)
			require.True(t, tgerr.Is(err, "CHAT_ADMIN_REQUIRED"), "%v", err)

			res, err := api.MessagesGetForumTopicsByID(ctx, &tg.MessagesGetForumTopicsByIDRequest{Peer: peer, Topics: []int{topic}})
			require.NoError(t, err)
			require.Len(t, res.Topics, 1)

			tp := res.Topics[0].(*tg.ForumTopic)
			require.True(t, tp.Closed)
			require.False(t, tp.My)
			require.Equal(t, "Музыка 🎵", tp.Title)
			require.Equal(t, 7, tp.TopMessage)
			require.Equal(t, 2, tp.UnreadCount) // Biba's reply and the edit

			return nil
		}))
	})
}
