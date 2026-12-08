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

func inputUser(u *tg.User) *tg.InputPeerUser {
	return &tg.InputPeerUser{UserID: u.ID, AccessHash: u.AccessHash}
}

// last returns the newest message of the caller's conversation with peer.
func last(ctx context.Context, t *testing.T, api *tg.Client, peer tg.InputPeerClass) *tg.Message {
	t.Helper()

	r, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 1})
	require.NoError(t, err)

	m, ok := r.AsModified()
	require.True(t, ok)
	require.NotEmpty(t, m.GetMessages())

	return m.GetMessages()[0].(*tg.Message)
}

func TestReplyAndEntities(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		// Biba sends m1, m2: ids 1, 2 on both sides.
		from, to, biba, boba := dm(ctx, t, srv, 2)
		bold := []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 0, Length: 5}}

		// Boba answers m1 in bold.
		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer:     inputUser(biba),
				Message:  "ответ",
				Entities: bold,
				ReplyTo:  &tg.InputReplyToMessage{ReplyToMsgID: 1},
				RandomID: 100,
			})

			return err
		}))

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			m := last(ctx, t, api, inputUser(boba))
			require.Equal(t, "ответ", m.Message)
			require.Equal(t, bold, m.Entities)

			reply, ok := m.ReplyTo.(*tg.MessageReplyHeader)
			require.True(t, ok, "%T", m.ReplyTo)
			require.Equal(t, 1, reply.ReplyToMsgID)

			// Biba replies to that answer (its id 3) and edits the formatting.
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer:     inputUser(boba),
				Message:  "ок",
				ReplyTo:  &tg.InputReplyToMessage{ReplyToMsgID: m.ID},
				RandomID: 101,
			})
			require.NoError(t, err)

			italic := []tg.MessageEntityClass{&tg.MessageEntityItalic{Offset: 0, Length: 2}}
			own := last(ctx, t, api, inputUser(boba))
			_, err = api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
				Peer:     inputUser(boba),
				ID:       own.ID,
				Message:  "ок!",
				Entities: italic,
			})
			require.NoError(t, err)

			return nil
		}))

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			m := last(ctx, t, api, inputUser(biba))
			require.Equal(t, "ок!", m.Message)
			require.Equal(t, []tg.MessageEntityClass{&tg.MessageEntityItalic{Offset: 0, Length: 2}}, m.Entities)

			reply, ok := m.ReplyTo.(*tg.MessageReplyHeader)
			require.True(t, ok, "%T", m.ReplyTo)
			require.Equal(t, 3, reply.ReplyToMsgID, "Boba's own id of his answer")

			return nil
		}))
	})
}

func TestForward(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		from, to, biba, boba := dm(ctx, t, srv, 1)
		bold := []tg.MessageEntityClass{&tg.MessageEntityBold{Offset: 0, Length: 3}}

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(biba), Message: "важное", Entities: bold, RandomID: 7,
			})

			return err
		}))

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			orig := last(ctx, t, api, inputUser(boba))

			// To Saved Messages.
			r, err := api.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
				FromPeer: inputUser(boba),
				ToPeer:   &tg.InputPeerSelf{},
				ID:       []int{orig.ID},
				RandomID: []int64{8},
			})
			require.NoError(t, err)

			upd, ok := r.(*tg.Updates)
			require.True(t, ok, "%T", r)
			require.Len(t, upd.Updates, 2)

			saved := last(ctx, t, api, &tg.InputPeerSelf{})
			require.Equal(t, "важное", saved.Message)
			require.Equal(t, bold, saved.Entities)

			fwd, ok := saved.GetFwdFrom()
			require.True(t, ok)
			require.Equal(t, &tg.PeerUser{UserID: boba.ID}, fwd.FromID)
			require.Equal(t, orig.Date, fwd.Date)

			// And back to Boba: still from Boba.
			_, err = api.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
				FromPeer: &tg.InputPeerSelf{},
				ToPeer:   inputUser(boba),
				ID:       []int{saved.ID},
				RandomID: []int64{9},
			})
			require.NoError(t, err)

			// An id from another chat forwards nothing.
			_, err = api.MessagesForwardMessages(ctx, &tg.MessagesForwardMessagesRequest{
				FromPeer: &tg.InputPeerSelf{},
				ToPeer:   inputUser(boba),
				ID:       []int{orig.ID},
				RandomID: []int64{10},
			})
			require.True(t, tgerr.Is(err, "MESSAGE_ID_INVALID"), "%v", err)

			return nil
		}))

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			m := last(ctx, t, api, inputUser(biba))
			require.Equal(t, "важное", m.Message)

			fwd, ok := m.GetFwdFrom()
			require.True(t, ok)
			require.Equal(t, &tg.PeerUser{UserID: boba.ID}, fwd.FromID)

			return nil
		}))
	})
}
