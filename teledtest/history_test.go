package teledtest_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/tg"

	"github.com/gotd/teled/teledtest"
)

// backends runs a test against the in-memory server and, where containers
// are available, the PostgreSQL one.
func backends(t *testing.T, f func(t *testing.T, srv *teledtest.Server)) {
	t.Run("Memory", func(t *testing.T) { f(t, teledtest.NewMemory(t)) })
	t.Run("PostgreSQL", func(t *testing.T) { f(t, teledtest.New(t)) })
}

// dm signs up two accounts, makes the second known to the first and sends
// n messages "m1".."mn" from the first to the second.
func dm(ctx context.Context, t *testing.T, srv *teledtest.Server, n int) (from, to *session.StorageMemory, fromUser *tg.User) {
	t.Helper()

	from, to = &session.StorageMemory{}, &session.StorageMemory{}

	var err error

	fromUser, err = srv.SignUp(ctx, from, "+15550003333", "Биба")
	require.NoError(t, err)
	toUser, err := srv.SignUp(ctx, to, "+15550004444", "Боба")
	require.NoError(t, err)

	require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
		for i := 1; i <= n; i++ {
			if _, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer:     &tg.InputPeerUser{UserID: toUser.ID, AccessHash: toUser.AccessHash},
				Message:  fmt.Sprintf("m%d", i),
				RandomID: int64(i),
			}); err != nil {
				return err
			}
		}

		return nil
	}))

	return from, to, fromUser
}

func texts(t *testing.T, r tg.MessagesMessagesClass) []string {
	t.Helper()

	m, ok := r.AsModified()
	require.True(t, ok)

	var out []string

	for _, msg := range m.GetMessages() {
		out = append(out, msg.(*tg.Message).Message)
	}

	return out
}

func TestHistoryOffsets(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		_, to, fromUser := dm(ctx, t, srv, 30)
		peer := &tg.InputPeerUser{UserID: fromUser.ID, AccessHash: fromUser.AccessHash}

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			get := func(req tg.MessagesGetHistoryRequest) []string {
				req.Peer = peer
				r, err := api.MessagesGetHistory(ctx, &req)
				require.NoError(t, err)

				return texts(t, r)
			}

			// The recipient's local ids follow the order: m<i> has id i.
			require.Equal(t, []string{"m30", "m29", "m28"}, get(tg.MessagesGetHistoryRequest{Limit: 3}))
			require.Equal(t, []string{"m10", "m9", "m8"}, get(tg.MessagesGetHistoryRequest{OffsetID: 11, Limit: 3}))
			require.Equal(t, []string{"m25", "m24"}, get(tg.MessagesGetHistoryRequest{AddOffset: 5, Limit: 2}))

			// Around a message: half newer (including it), half older.
			require.Equal(t, []string{"m13", "m12", "m11", "m10", "m9", "m8"},
				get(tg.MessagesGetHistoryRequest{OffsetID: 11, AddOffset: -3, Limit: 6}))

			// Forward from a message.
			require.Equal(t, []string{"m24", "m23", "m22", "m21"},
				get(tg.MessagesGetHistoryRequest{OffsetID: 21, AddOffset: -4, Limit: 4}))
			require.Equal(t, []string{"m30", "m29"},
				get(tg.MessagesGetHistoryRequest{OffsetID: 29, AddOffset: -10, Limit: 10}),
				"fewer newer messages than asked: the page ends at the newest")

			// Bounds.
			require.Equal(t, []string{"m9", "m8", "m7", "m6"},
				get(tg.MessagesGetHistoryRequest{MinID: 5, MaxID: 10, Limit: 100}))

			return nil
		}))
	})
}

func TestDeleteReachesPeer(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		from, to, fromUser := dm(ctx, t, srv, 3)

		var state *tg.UpdatesState

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			var err error

			state, err = api.UpdatesGetState(ctx)

			return err
		}))

		// The sender deletes its m3 (its local id 3).
		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			_, err := api.MessagesDeleteMessages(ctx, &tg.MessagesDeleteMessagesRequest{
				Revoke: true,
				ID:     []int{3},
			})

			return err
		}))

		// The recipient learns which of its messages went.
		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			diff, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{
				Pts: state.Pts, Date: state.Date, Qts: state.Qts,
			})
			require.NoError(t, err)

			d, ok := diff.(*tg.UpdatesDifference)
			require.True(t, ok, "%T", diff)

			var deleted []int

			for _, u := range d.OtherUpdates {
				if u, ok := u.(*tg.UpdateDeleteMessages); ok {
					deleted = append(deleted, u.Messages...)
				}
			}

			require.Equal(t, []int{3}, deleted)

			r, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
				Peer:  &tg.InputPeerUser{UserID: fromUser.ID, AccessHash: fromUser.AccessHash},
				Limit: 10,
			})
			require.NoError(t, err)
			require.Equal(t, []string{"m2", "m1"}, texts(t, r))

			return nil
		}))
	})
}
