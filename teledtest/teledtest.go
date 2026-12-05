// Package teledtest runs a real teled Telegram server in-process for tests.
//
// New starts a fully-migrated server on a random local port backed by a
// throwaway PostgreSQL container, shut down automatically on test cleanup. It is
// the embeddable counterpart to gotd's tgtest: where tgtest makes you stub each
// RPC by hand, teledtest gives you the actual teled implementation (auth, DMs,
// media, bots, BotFather) to test a client against.
//
//	srv := teledtest.New(t)
//	err := srv.Run(ctx, nil, func(api *tg.Client) error {
//	    _, err := api.HelpGetConfig(ctx)
//	    return err
//	})
//
// NewMemory runs the server with all state in memory, no container needed,
// which suits tests of many accounts: SignUpMany registers them and returns
// their sessions. Faults make the server misbehave the way Telegram does
// (flood waits, freezes, bans, revoked sessions, slow or lost answers), and
// a Proxy is what a group of accounts connects through and loses together.
// e2e/fleet_test.go runs gotd's fleet.Manager on all of it.
package teledtest

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest"

	"github.com/gotd/log/logzap"

	"github.com/gotd/td/crypto"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"

	"github.com/gotd/teled/faults"
	"github.com/gotd/teled/internal/db"
	"github.com/gotd/teled/internal/objstore"
	"github.com/gotd/teled/internal/obs"
	"github.com/gotd/teled/internal/pgtest"
	"github.com/gotd/teled/server"
)

// dc is the datacenter id the in-process server advertises and clients dial.
const dc = 2

// Server is a running in-process teled server with helpers to connect clients.
type Server struct {
	// DC is the datacenter id clients should dial.
	DC int
	// Addr is the server's listen address.
	Addr *net.TCPAddr
	// Keys are the server public keys, for telegram.Options.PublicKeys.
	Keys []telegram.PublicKey

	tb     testing.TB
	pool   *pgxpool.Pool
	faults *faults.Faults
}

// Options of a test server.
type Options struct {
	// Memory keeps all state in memory instead of a PostgreSQL container:
	// it starts at once and runs anywhere, for tests with many accounts.
	Memory bool
	// Faults make the server misbehave on purpose. Defaults to faults with
	// none set, see Server.Faults.
	Faults *faults.Faults
	// TracerProvider traces the server, e.g. to check that a client's trace
	// goes on in it (tgtrace). Optional.
	TracerProvider trace.TracerProvider
}

// New starts a teled server backed by a throwaway PostgreSQL container and
// returns it. The server, database and connections are torn down on test
// cleanup. The test is skipped on hosts without container support.
func New(tb testing.TB) *Server {
	tb.Helper()

	return NewWithOptions(tb, Options{})
}

// NewMemory starts a teled server that keeps all state in memory.
func NewMemory(tb testing.TB) *Server {
	tb.Helper()

	return NewWithOptions(tb, Options{Memory: true})
}

// NewWithOptions starts a teled server with options.
func NewWithOptions(tb testing.TB, opts Options) *Server {
	tb.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	tb.Cleanup(cancel)

	if opts.Faults == nil {
		opts.Faults = faults.New()
	}

	var pool *pgxpool.Pool

	if !opts.Memory {
		dsn := pgtest.New(tb) // skips the test when containers are unavailable.
		if err := server.Migrate(dsn); err != nil {
			tb.Fatalf("teledtest: migrate: %v", err)
		}

		p, err := db.Open(ctx, dsn, obs.Providers{})
		if err != nil {
			tb.Fatalf("teledtest: open db: %v", err)
		}

		tb.Cleanup(p.Close)

		pool = p
	}

	key, err := rsa.GenerateKey(rand.Reader, crypto.RSAKeyBits)
	if err != nil {
		tb.Fatalf("teledtest: generate key: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("teledtest: listen: %v", err)
	}

	addr := ln.Addr().(*net.TCPAddr)

	store, err := objstore.NewFS(tb.TempDir(), obs.Providers{})
	if err != nil {
		tb.Fatalf("teledtest: object store: %v", err)
	}

	lg := logzap.New(zaptest.NewLogger(tb, zaptest.Level(zapcore.WarnLevel)))
	srv := server.New(key, pool, store, server.Options{
		DC:     dc,
		Host:   addr.IP.String(),
		Port:   addr.Port,
		Logger: lg,
		Faults: opts.Faults,

		TracerProvider: opts.TracerProvider,
	})

	done := make(chan struct{})

	var serveErr error

	go func() {
		defer close(done)

		serveErr = srv.Serve(ctx, ln)
	}()

	tb.Cleanup(func() {
		cancel()
		<-done

		if serveErr != nil && !errors.Is(serveErr, context.Canceled) {
			tb.Errorf("teledtest: serve: %v", serveErr)
		}
	})

	return &Server{
		DC:     dc,
		Addr:   addr,
		Keys:   []telegram.PublicKey{srv.Key()},
		tb:     tb,
		pool:   pool,
		faults: opts.Faults,
	}
}

// Faults returns the faults of the server, to make it misbehave.
func (s *Server) Faults() *faults.Faults { return s.faults }

// Pool returns the server's PostgreSQL pool, for tests that assert on stored
// state directly; nil for a server in memory.
func (s *Server) Pool() *pgxpool.Pool { return s.pool }

// Client builds a gotd client wired to this server. A nil storage uses a fresh
// in-memory session.
func (s *Server) Client(storage session.Storage) *telegram.Client {
	return telegram.NewClient(telegram.TestAppID, telegram.TestAppHash, s.ClientOptions(storage))
}

// ClientOptions returns the options of a gotd client of this server, e.g.
// for gotd's fleet.Manager. A nil storage uses a fresh in-memory session.
func (s *Server) ClientOptions(storage session.Storage) telegram.Options {
	return s.clientOptions(storage, s.Addr)
}

func (s *Server) clientOptions(storage session.Storage, addr *net.TCPAddr) telegram.Options {
	if storage == nil {
		storage = &session.StorageMemory{}
	}

	return telegram.Options{
		PublicKeys:     s.Keys,
		DC:             s.DC,
		DCList:         dcs.List{Options: []tg.DCOption{{ID: s.DC, IPAddress: addr.IP.String(), Port: addr.Port}}},
		Resolver:       dcs.Plain(dcs.PlainOptions{}),
		NoUpdates:      true,
		Logger:         logzap.New(zaptest.NewLogger(s.tb, zaptest.Level(zapcore.WarnLevel)).Named("client")),
		SessionStorage: storage,
		RetryInterval:  100 * time.Millisecond,
	}
}

// Run connects a client (using storage, or a fresh in-memory session when nil),
// invokes fn with the raw API, and disconnects.
func (s *Server) Run(ctx context.Context, storage session.Storage, fn func(api *tg.Client) error) error {
	client := s.Client(storage)

	return client.Run(ctx, func(ctx context.Context) error {
		return fn(client.API())
	})
}
