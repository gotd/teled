package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/gotd/log/logzap"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/telegram/fleet"
	"github.com/gotd/td/telegram/fleet/fleethttp"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/transport"

	"github.com/gotd/teled/teledtest"
)

// fleetAccounts is the size of the fleet, TELED_FLEET_ACCOUNTS to change it.
func fleetAccounts(t *testing.T) int {
	if v := os.Getenv("TELED_FLEET_ACCOUNTS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)

		return n
	}

	return 24
}

// fleetEvents records what the fleet reported.
type fleetEvents struct {
	mux      sync.Mutex
	lost     map[string]fleet.Event
	outliers map[string][]fleet.Signal
	stopped  map[string]error
	floods   map[string]int
}

func (e *fleetEvents) get(f func()) {
	e.mux.Lock()
	defer e.mux.Unlock()

	f()
}

// TestFleet runs a fleet of accounts with gotd's fleet.Manager against
// teled, through three proxies, and makes accounts and a proxy fail the way
// Telegram and networks do: a freeze, a ban, a revoked session, flood waits,
// a dead proxy. The fleet must tell each apart.
func TestFleet(t *testing.T) {
	n := fleetAccounts(t)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	srv := teledtest.NewMemory(t)
	faults := srv.Faults()
	proxies := map[string]*teledtest.Proxy{}

	groups := []string{"proxy-a", "proxy-b", "proxy-c"}
	for _, g := range groups {
		proxies[g] = srv.Proxy()
	}

	// One more for a lazy account.
	accounts, err := srv.SignUpMany(ctx, n+1, 16)
	require.NoError(t, err)

	// Connections through proxy-c after it comes back.
	reconnects := &dialLog{}

	ev := &fleetEvents{
		lost:     map[string]fleet.Event{},
		outliers: map[string][]fleet.Signal{},
		stopped:  map[string]error{},
		floods:   map[string]int{},
	}
	f, err := fleet.New(fleet.Options{
		Window: 3 * time.Second,
		// A few seconds of flood wait stand out in a test.
		OutlierMin: map[fleet.Signal]float64{fleet.FloodWait: 5},
		OnLost: func(e fleet.Event) {
			ev.get(func() { ev.lost[e.Account] = e })
		},
		OnOutlier: func(o fleet.Outlier) {
			ev.get(func() { ev.outliers[o.Status.Account] = append(ev.outliers[o.Status.Account], o.Signal) })
		},
		OnFloodWait: func(r fleet.Request) {
			ev.get(func() { ev.floods[r.Account]++ })
		},
	})
	require.NoError(t, err)

	store := fleet.NewMemoryStore()
	m, err := fleet.NewManager(fleet.ManagerOptions{
		Store:         store,
		Fleet:         f,
		CheckInterval: -1,
		IdleTimeout:   time.Second,
		// A group connects at most 50 times a second: its accounts come
		// back one after another, not all at once.
		Limits: func(string) fleet.Limit { return fleet.Limit{Connects: connectsPerGroup} },
		Options: func(s fleet.Spec) (telegram.Options, error) {
			opts := proxies[s.Group].ClientOptions(nil)

			opts.Logger = logzap.New(zap.NewNop())
			if s.Group == "proxy-c" {
				opts.Resolver = reconnects.wrap(opts.Resolver)
			}

			return opts, nil
		},
		// The work of an account: read its dialogs, as a bot or a userbot
		// polls something, and carry on through flood waits and a freeze.
		Run: func(ctx context.Context, member *fleet.Member) error {
			api := member.Telegram().API()
			for {
				_, err := api.MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
					OffsetPeer: &tg.InputPeerEmpty{}, Limit: 1,
				})
				switch {
				case ctx.Err() != nil:
					return nil
				case fleet.IsFinal(err):
					return err
				}

				select {
				case <-ctx.Done():
					return nil
				case <-time.After(100 * time.Millisecond):
				}
			}
		},
		OnStop: func(s fleet.Spec, err error) {
			ev.get(func() { ev.stopped[s.Name] = err })
		},
	})
	require.NoError(t, err)

	users := map[string]int64{}

	for i, a := range accounts {
		data, err := (&session.Loader{Storage: a.Session}).Load(ctx)
		require.NoError(t, err)

		spec := fleet.Spec{Name: fmt.Sprintf("acc-%03d", i), Group: groups[i%len(groups)]}
		if i == n {
			spec = fleet.Spec{Name: "lazy", Group: "proxy-a", Lazy: true}
		}

		users[spec.Name] = a.User.ID
		require.NoError(t, m.Import(ctx, spec, data))
	}

	runCtx, stop := context.WithCancel(ctx)

	done := make(chan struct{})
	go func() { defer close(done); _ = m.Run(runCtx) }()

	defer func() { stop(); <-done }()

	state := func(name string) fleet.State {
		a, ok := f.Lookup(name)
		if !ok {
			return fleet.StateIdle
		}

		return a.Status().State
	}
	eventually := func(msg string, cond func() bool) {
		t.Helper()
		require.Eventually(t, cond, 30*time.Second, 20*time.Millisecond, msg)
	}

	start := time.Now()

	eventually("all accounts ready", func() bool { return f.Counts()[fleet.StateReady] == n })
	t.Logf("%d accounts ready in %s", n, time.Since(start).Round(time.Millisecond))

	// acc-000..002 are in proxy-a, -b, -c; the victims are in proxy-a and
	// proxy-b, so proxy-c can die alone.
	frozen, banned, revoked, flooded := "acc-000", "acc-003", "acc-006", "acc-009"

	faults.Freeze(users[frozen], time.Now().Add(30*24*time.Hour))
	faults.Ban(users[banned])
	faults.Revoke(users[revoked])
	faults.FloodWait(users[flooded], "messages.getDialogs", 3*time.Second)

	eventually("frozen", func() bool { return state(frozen) == fleet.StateFrozen })
	eventually("banned", func() bool { return state(banned) == fleet.StateBanned })
	eventually("revoked", func() bool { return state(revoked) == fleet.StateAuthLost })
	eventually("flood wait outlier", func() bool {
		var got []fleet.Signal

		ev.get(func() { got = ev.outliers[flooded] })

		return len(got) > 0
	})

	ev.get(func() {
		// Lost accounts come with what they did before.
		for _, name := range []string{frozen, banned, revoked} {
			e, ok := ev.lost[name]
			require.True(t, ok, name)
			require.NotNil(t, e.Dump, name)
			require.NotEmpty(t, e.Dump.Entries, name)
		}

		require.Equal(t, "proxy-a", ev.lost[frozen].Group)
		require.Positive(t, ev.floods[flooded])
		require.Contains(t, ev.outliers[flooded], fleet.FloodWait)

		for name := range ev.outliers {
			require.Equal(t, flooded, name, "only the flooded account stands out")
		}
	})

	// A ban and a lost session stop their accounts for good; a freeze and
	// flood waits do not.
	eventually("final stops", func() bool {
		var ok bool

		ev.get(func() {
			ok = fleet.IsFinal(ev.stopped[banned]) && fleet.IsFinal(ev.stopped[revoked])
		})

		return ok
	})

	running := map[string]bool{}
	for _, name := range m.Running() {
		running[name] = true
	}

	require.False(t, running[banned])
	require.False(t, running[revoked])
	require.True(t, running[frozen])
	require.True(t, running[flooded])

	// The freeze ends with an appeal; the health check finds out.
	faults.Unfreeze(users[frozen])
	h, err := m.Check(ctx, frozen)
	require.NoError(t, err)
	require.True(t, h.OK(), h.Err)
	require.Equal(t, fleet.StateReady, state(frozen))
	faults.Clear(users[flooded])

	// A proxy dies: its whole group disconnects, the rest stay.
	group := func(name string) fleet.GroupStatus {
		for _, g := range f.Groups() {
			if g.Group == name {
				return g
			}
		}

		return fleet.GroupStatus{}
	}

	proxies["proxy-c"].Down()
	eventually("proxy-c down", func() bool { return group("proxy-c").Connected() == 0 })
	require.Greater(t, group("proxy-a").Connected(), 0.5)
	require.Greater(t, group("proxy-b").Connected(), 0.5)

	for _, name := range m.Running() {
		if a, _ := f.Lookup(name); a.Group() == "proxy-c" {
			require.NotContains(t, []fleet.State{fleet.StateBanned, fleet.StateAuthLost, fleet.StateFrozen}, state(name))
		}
	}

	var groupC int

	for _, name := range m.Running() {
		if a, _ := f.Lookup(name); a.Group() == "proxy-c" {
			groupC++
		}
	}

	reconnects.reset()
	proxies["proxy-c"].Up()
	eventually("proxy-c back", func() bool { return group("proxy-c").Connected() == 1 })

	// The group came back at its budget, not at once.
	dials, spread := reconnects.stats()
	require.GreaterOrEqual(t, dials, groupC)

	if groupC > 1 {
		want := time.Duration(groupC-1) * time.Second / connectsPerGroup
		require.GreaterOrEqual(t, spread, want*8/10, "%d reconnects", dials)
	}

	t.Logf("proxy-c: %d accounts reconnected over %s", groupC, spread.Round(time.Millisecond))

	// A lazy account runs only while it is used.
	require.NotContains(t, m.Running(), "lazy")
	require.NoError(t, m.Do(ctx, "lazy", func(ctx context.Context, member *fleet.Member) error {
		self, err := member.Telegram().Self(ctx)
		if err != nil {
			return err
		}

		require.Equal(t, users["lazy"], self.ID)

		return nil
	}))
	require.Contains(t, m.Running(), "lazy")
	eventually("lazy idle", func() bool { return !slices.Contains(m.Running(), "lazy") })
	require.Equal(t, fleet.StateIdle, state("lazy"))

	// The admin API sees the same.
	api := httptest.NewServer(fleethttp.Handler(m, fleethttp.Options{MaxUnready: 0.5}))
	defer api.Close()

	res, err := http.Get(api.URL + "/healthz")
	require.NoError(t, err)

	_ = res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.URL+"/accounts/"+flooded+"/pause",
		strings.NewReader(`{"reason":"flood wait outlier"}`))
	require.NoError(t, err)
	res, err = http.DefaultClient.Do(req)
	require.NoError(t, err)

	_ = res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)

	s, err := store.Account(ctx, flooded)
	require.NoError(t, err)
	require.True(t, s.Paused)

	// The flood waits were the faults' doing.
	require.Positive(t, faults.Hits(users[flooded], "messages.getDialogs"))
}

// connectsPerGroup is the connect budget of a group in TestFleet.
const connectsPerGroup = 50

// dialLog records when the clients of a group connect.
type dialLog struct {
	mux   sync.Mutex
	times []time.Time
}

func (d *dialLog) wrap(next dcs.Resolver) dcs.Resolver {
	return loggedResolver{next: next, log: d}
}

func (d *dialLog) add() {
	d.mux.Lock()
	d.times = append(d.times, time.Now())
	d.mux.Unlock()
}

func (d *dialLog) reset() {
	d.mux.Lock()
	d.times = nil
	d.mux.Unlock()
}

// stats returns the number of connections and the time between the first
// and the last.
func (d *dialLog) stats() (int, time.Duration) {
	d.mux.Lock()
	defer d.mux.Unlock()

	if len(d.times) == 0 {
		return 0, 0
	}

	first, last := d.times[0], d.times[0]
	for _, t := range d.times {
		first, last = minTime(first, t), maxTime(last, t)
	}

	return len(d.times), last.Sub(first)
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}

	return b
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}

	return b
}

type loggedResolver struct {
	next dcs.Resolver
	log  *dialLog
}

func (r loggedResolver) Primary(ctx context.Context, dc int, list dcs.List) (transport.Conn, error) {
	r.log.add()

	return r.next.Primary(ctx, dc, list)
}

func (r loggedResolver) MediaOnly(ctx context.Context, dc int, list dcs.List) (transport.Conn, error) {
	r.log.add()

	return r.next.MediaOnly(ctx, dc, list)
}

func (r loggedResolver) CDN(ctx context.Context, dc int, list dcs.List) (transport.Conn, error) {
	r.log.add()

	return r.next.CDN(ctx, dc, list)
}
