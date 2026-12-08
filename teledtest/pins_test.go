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

// pinnedIDs returns the ids messages.search lists for the caller's pinned
// messages with peer.
func pinnedIDs(ctx context.Context, t *testing.T, api *tg.Client, peer tg.InputPeerClass) []int {
	t.Helper()

	r, err := api.MessagesSearch(ctx, &tg.MessagesSearchRequest{
		Peer:   peer,
		Filter: &tg.InputMessagesFilterPinned{},
		Limit:  10,
	})
	require.NoError(t, err)

	m, ok := r.AsModified()
	require.True(t, ok)

	var ids []int

	for _, msg := range m.GetMessages() {
		msg := msg.(*tg.Message)
		require.True(t, msg.Pinned, "message %d", msg.ID)

		ids = append(ids, msg.ID)
	}

	return ids
}

// fullPinned returns the pinned_msg_id users.getFullUser reports for u.
func fullPinned(ctx context.Context, t *testing.T, api *tg.Client, u *tg.User) int {
	t.Helper()

	full, err := api.UsersGetFullUser(ctx, &tg.InputUser{UserID: u.ID, AccessHash: u.AccessHash})
	require.NoError(t, err)

	require.True(t, full.FullUser.CanPinMessage, "can_pin_message")

	id, _ := full.FullUser.GetPinnedMsgID()

	return id
}

// otherUpdates returns the other_updates of the difference since state.
func otherUpdates(ctx context.Context, t *testing.T, api *tg.Client, state *tg.UpdatesState) []tg.UpdateClass {
	t.Helper()

	diff, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{
		Pts: state.Pts, Date: state.Date, Qts: state.Qts,
	})
	require.NoError(t, err)

	d, ok := diff.(*tg.UpdatesDifference)
	require.True(t, ok, "%T", diff)

	return d.OtherUpdates
}

func getState(ctx context.Context, t *testing.T, srv *teledtest.Server, storage *session.StorageMemory) *tg.UpdatesState {
	t.Helper()

	var state *tg.UpdatesState

	require.NoError(t, srv.Run(ctx, storage, func(api *tg.Client) error {
		var err error

		state, err = api.UpdatesGetState(ctx)

		return err
	}))

	return state
}

func TestPinnedMessages(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		// m1..m3 have ids 1..3 on both sides. Boba then writes to Saved
		// Messages (his id 4), so Biba's m4 is Boba's 5.
		from, to, biba, boba := dm(ctx, t, srv, 3)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: &tg.InputPeerSelf{}, Message: "note", RandomID: 50,
			})

			return err
		}))
		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(boba), Message: "m4", RandomID: 4,
			})

			return err
		}))

		state := getState(ctx, t, srv, to)

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			r, err := api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Peer: inputUser(boba), ID: 4,
			})
			require.NoError(t, err)

			upd, ok := r.(*tg.Updates)
			require.True(t, ok, "%T", r)
			require.Len(t, upd.Updates, 1)

			pin, ok := upd.Updates[0].(*tg.UpdatePinnedMessages)
			require.True(t, ok, "%T", upd.Updates[0])
			require.True(t, pin.Pinned)
			require.Equal(t, &tg.PeerUser{UserID: boba.ID}, pin.Peer)
			require.Equal(t, []int{4}, pin.Messages)
			require.Equal(t, 1, pin.PtsCount)

			st, err := api.UpdatesGetState(ctx)
			require.NoError(t, err)
			require.Equal(t, st.Pts, pin.Pts)

			// A one-sided pin stays with Biba.
			_, err = api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Peer: inputUser(boba), ID: 1, PmOneside: true,
			})
			require.NoError(t, err)

			_, err = api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Peer: inputUser(boba), ID: 100,
			})
			require.True(t, tgerr.Is(err, "MESSAGE_ID_INVALID"), "%v", err)

			require.Equal(t, []int{4, 1}, pinnedIDs(ctx, t, api, inputUser(boba)))
			require.Equal(t, 4, fullPinned(ctx, t, api, boba))

			return nil
		}))

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			// Boba replays the pin under his own id.
			var pins []*tg.UpdatePinnedMessages

			for _, u := range otherUpdates(ctx, t, api, state) {
				if u, ok := u.(*tg.UpdatePinnedMessages); ok {
					pins = append(pins, u)
				}
			}

			require.Len(t, pins, 1)
			require.Equal(t, &tg.PeerUser{UserID: biba.ID}, pins[0].Peer)
			require.Equal(t, []int{5}, pins[0].Messages)
			require.True(t, pins[0].Pinned)

			m := last(ctx, t, api, inputUser(biba))
			require.Equal(t, 5, m.ID)
			require.True(t, m.Pinned)

			require.Equal(t, []int{5}, pinnedIDs(ctx, t, api, inputUser(biba)))
			require.Equal(t, 5, fullPinned(ctx, t, api, biba))

			// Boba unpins for both.
			_, err := api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Peer: inputUser(biba), ID: 5, Unpin: true,
			})
			require.NoError(t, err)

			require.Empty(t, pinnedIDs(ctx, t, api, inputUser(biba)))
			require.Zero(t, fullPinned(ctx, t, api, biba))

			return nil
		}))

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			require.Equal(t, []int{1}, pinnedIDs(ctx, t, api, inputUser(boba)))
			require.False(t, last(ctx, t, api, inputUser(boba)).Pinned)

			return nil
		}))
	})
}
