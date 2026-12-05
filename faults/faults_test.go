package faults

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/tgerr"
)

func TestRules(t *testing.T) {
	ctx := context.Background()
	f := New()
	require.Equal(t, Result{}, f.Apply(ctx, 1, "messages.sendMessage"))

	f.Add(1, Rule{Method: "messages.*", Err: tgerr.New(500, "A"), Times: 2})
	remove := f.Add(1, Rule{Method: "messages.sendMessage", Err: tgerr.New(500, "B")})
	require.True(t, tgerr.Is(f.Apply(ctx, 1, "messages.sendMessage").Err, "B"), "later rules first")
	remove()
	require.True(t, tgerr.Is(f.Apply(ctx, 1, "messages.sendMessage").Err, "A"))
	require.True(t, tgerr.Is(f.Apply(ctx, 1, "messages.getDialogs").Err, "A"))
	require.NoError(t, f.Apply(ctx, 1, "messages.sendMessage").Err, "Times ran out")
	require.Equal(t, 2, f.Hits(1, "messages.sendMessage"))
	require.Equal(t, 3, f.Hits(1, ""))

	// Rules of All apply to every user, after their own.
	f.Add(All, Rule{Method: "help.getConfig", Drop: true})
	require.True(t, f.Apply(ctx, 2, "help.getConfig").Drop)
	require.True(t, f.Apply(ctx, All, "help.getConfig").Drop)
	f.Add(2, Rule{Method: "help.getConfig", Err: tgerr.New(500, "OWN")})
	require.True(t, tgerr.Is(f.Apply(ctx, 2, "help.getConfig").Err, "OWN"))

	start := time.Now()

	f.Add(3, Rule{Delay: 50 * time.Millisecond})
	require.Equal(t, Result{}, f.Apply(ctx, 3, "users.getUsers"))
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, f.Apply(canceled, 3, "users.getUsers").Err, context.Canceled)

	d, ok := tgerr.AsFloodWait(f.Apply(ctx, 4, "x").Err)
	require.False(t, ok, d)
	f.FloodWait(4, "", 1500*time.Millisecond)
	d, ok = tgerr.AsFloodWait(f.Apply(ctx, 4, "x").Err)
	require.True(t, ok)
	require.Equal(t, 2*time.Second, d)

	f.Clear(4)
	require.NoError(t, f.Apply(ctx, 4, "x").Err)
}

func TestFreeze(t *testing.T) {
	ctx := context.Background()
	f := New()
	_, ok := f.FreezeState(1)
	require.False(t, ok)

	until := time.Now().Add(time.Hour)
	f.Freeze(1, until)
	fr, ok := f.FreezeState(1)
	require.True(t, ok)
	require.Equal(t, until, fr.Until)
	require.NotEmpty(t, fr.AppealURL)

	require.True(t, tgerr.Is(f.Apply(ctx, 1, "messages.sendMessage").Err, "FROZEN_METHOD_INVALID"))

	for _, m := range []string{"help.getAppConfig", "updates.getState", "users.getUsers", "auth.logOut"} {
		require.NoError(t, f.Apply(ctx, 1, m).Err, m)
	}

	require.NoError(t, f.Apply(ctx, 2, "messages.sendMessage").Err, "others are not frozen")

	f.Unfreeze(1)
	require.NoError(t, f.Apply(ctx, 1, "messages.sendMessage").Err)

	var nilFaults *Faults
	require.Equal(t, Result{}, nilFaults.Apply(ctx, 1, "x"))
	_, ok = nilFaults.FreezeState(1)
	require.False(t, ok)
}
