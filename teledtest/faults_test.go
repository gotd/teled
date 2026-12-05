package teledtest_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled/faults"
	"github.com/gotd/teled/teledtest"
)

func TestFaults(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	srv := teledtest.NewMemory(t)
	f := srv.Faults()

	storage := &session.StorageMemory{}
	user, err := srv.SignUp(ctx, storage, "+15550001111", "Ada")
	require.NoError(t, err)

	client := srv.Client(storage)
	require.NoError(t, client.Run(ctx, func(ctx context.Context) error {
		api := client.API()
		self := &tg.InputPeerSelf{}
		send := func() error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: self, Message: "hi", RandomID: time.Now().UnixNano(),
			})

			return err
		}
		require.NoError(t, send())

		// A flood wait of one method, twice.
		f.Add(user.ID, faults.Rule{Method: "messages.sendMessage", Err: tgerr.New(420, "FLOOD_WAIT_7"), Times: 2})

		for range 2 {
			d, ok := tgerr.AsFloodWait(send())
			require.True(t, ok)
			require.Equal(t, 7*time.Second, d)
		}

		require.NoError(t, send())
		require.Equal(t, 2, f.Hits(user.ID, "messages.sendMessage"))

		remove := f.FloodWait(user.ID, "messages.*", 30*time.Second)
		_, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 1})
		d, ok := tgerr.AsFloodWait(err)
		require.True(t, ok)
		require.Equal(t, 30*time.Second, d)
		remove()
		require.NoError(t, send())

		// Slow answers.
		remove = f.Add(user.ID, faults.Rule{Method: "help.getConfig", Delay: 300 * time.Millisecond})
		start := time.Now()
		_, err = api.HelpGetConfig(ctx)
		require.NoError(t, err)
		require.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
		remove()

		// A lost answer: the client times out.
		// The client sends it again while it has no answer: drop all of them.
		remove = f.Add(user.ID, faults.Rule{Method: "help.getConfig", Drop: true})
		short, cancelShort := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err = api.HelpGetConfig(short)

		cancelShort()
		require.ErrorIs(t, err, context.DeadlineExceeded)
		remove()

		// Freeze: app config tells, writes fail, reads work.
		until := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Second)
		f.Freeze(user.ID, until)

		st, err := client.FreezeState(ctx)
		require.NoError(t, err)
		require.True(t, st.Frozen())
		require.Equal(t, until.Unix(), st.Until.Unix())
		require.True(t, telegram.IsFrozen(send()))

		_, err = client.Self(ctx)
		require.NoError(t, err)
		f.Unfreeze(user.ID)

		st, err = client.FreezeState(ctx)
		require.NoError(t, err)
		require.False(t, st.Frozen())
		require.NoError(t, send())

		// Ban and revoke.
		remove = f.Ban(user.ID)

		require.True(t, telegram.IsAccountBanned(send()))
		remove()
		f.Revoke(user.ID)
		require.True(t, telegram.IsAuthLost(send()))
		f.Clear(user.ID)
		require.NoError(t, send())

		return nil
	}))
}

func TestProxy(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	srv := teledtest.NewMemory(t)
	p := srv.Proxy()

	storage := &session.StorageMemory{}
	_, err := srv.SignUp(ctx, storage, "+15550002222", "Bob")
	require.NoError(t, err)

	var state atomic.Int32

	opts := p.ClientOptions(storage)
	opts.OnConnectionStateEvent = func(e telegram.ConnectionStateEvent) { state.Store(int32(e.State)) }
	client := telegram.NewClient(telegram.TestAppID, telegram.TestAppHash, opts)

	wait := func(want telegram.ConnectionState) {
		t.Helper()
		require.Eventually(t, func() bool { return telegram.ConnectionState(state.Load()) == want },
			20*time.Second, 10*time.Millisecond, "no %s", want)
	}

	require.NoError(t, client.Run(ctx, func(ctx context.Context) error {
		_, err := client.Self(ctx)
		require.NoError(t, err)

		p.Down()
		wait(telegram.ConnectionStateDisconnected)

		short, cancelShort := context.WithTimeout(ctx, 300*time.Millisecond)
		_, err = client.Self(short)

		cancelShort()
		require.Error(t, err)

		p.Up()
		wait(telegram.ConnectionStateReady)

		_, err = client.Self(ctx)
		require.NoError(t, err)

		return nil
	}))
}

// A connection closed before its transport tag fails alone, not the server.
func TestServerSurvivesHangUp(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	srv := teledtest.NewMemory(t)
	for range 3 {
		c, err := net.Dial("tcp", srv.Addr.String())
		require.NoError(t, err)
		require.NoError(t, c.Close())
	}

	_, err := srv.SignUp(ctx, nil, "+15550003333", "Eve")
	require.NoError(t, err)
}
