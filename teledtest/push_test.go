package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"

	"github.com/gotd/teled/teledtest"
)

// listen connects storage's account with updates on and returns the updates
// the server pushes to it, once its session is known to the server.
func listen(ctx context.Context, t *testing.T, srv *teledtest.Server, storage *session.StorageMemory) chan tg.UpdateClass {
	t.Helper()

	ctx, cancel := context.WithCancel(ctx)
	ch := make(chan tg.UpdateClass, 100)
	ready := make(chan struct{})
	done := make(chan struct{})

	opts := srv.ClientOptions(storage)
	opts.NoUpdates = false
	opts.UpdateHandler = telegram.UpdateHandlerFunc(func(_ context.Context, u tg.UpdatesClass) error {
		if u, ok := u.(*tg.Updates); ok {
			for _, upd := range u.Updates {
				ch <- upd
			}
		}

		return nil
	})

	client := telegram.NewClient(telegram.TestAppID, telegram.TestAppHash, opts)

	go func() {
		defer close(done)

		_ = client.Run(ctx, func(ctx context.Context) error {
			// A request registers the session for pushes.
			if _, err := client.API().UpdatesGetState(ctx); err != nil {
				return err
			}

			close(ready)
			<-ctx.Done()

			return ctx.Err()
		})
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	select {
	case <-ready:
	case <-done:
		t.Fatal("listen: client stopped")
	}

	return ch
}

// next returns the first pushed update of type T. Updates of other types
// stay queued: the client handles update containers concurrently, so two
// pushes may arrive in either order.
func next[T tg.UpdateClass](t *testing.T, ch chan tg.UpdateClass) T {
	t.Helper()

	timeout := time.After(10 * time.Second)

	var skipped []tg.UpdateClass

	defer func() {
		for _, u := range skipped {
			ch <- u
		}
	}()

	for {
		select {
		case u := <-ch:
			if u, ok := u.(T); ok {
				return u
			}

			skipped = append(skipped, u)
		case <-timeout:
			var zero T

			t.Fatalf("no %T pushed", zero)

			return zero
		}
	}
}

func TestPushPinAndReaction(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		// Boba's note to himself shifts his ids: Biba's m2 is Boba's 3.
		from, to, biba, boba := dm(ctx, t, srv, 1)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: &tg.InputPeerSelf{}, Message: "note", RandomID: 50,
			})

			return err
		}))

		updates := listen(ctx, t, srv, to)

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			if _, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(boba), Message: "m2", RandomID: 2,
			}); err != nil {
				return err
			}

			if _, err := api.MessagesUpdatePinnedMessage(ctx, &tg.MessagesUpdatePinnedMessageRequest{
				Peer: inputUser(boba), ID: 2,
			}); err != nil {
				return err
			}

			_, err := react(ctx, api, inputUser(boba), 2, "🔥")

			return err
		}))

		pin := next[*tg.UpdatePinnedMessages](t, updates)
		require.Equal(t, &tg.PeerUser{UserID: biba.ID}, pin.Peer)
		require.Equal(t, []int{3}, pin.Messages)
		require.True(t, pin.Pinned)

		r := next[*tg.UpdateMessageReactions](t, updates)
		require.Equal(t, &tg.PeerUser{UserID: biba.ID}, r.Peer)
		require.Equal(t, 3, r.MsgID)
		require.Equal(t, map[string]int{"🔥": 1}, counts(t, r.Reactions))
	})
}
