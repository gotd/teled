package teledtest

import (
	"context"
	"fmt"
	"net"
	"sync"

	"github.com/go-faster/errors"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/dcs"
	"github.com/gotd/td/tg"
)

// SignUp registers a new account with the phone and stores its session in
// storage: a client with that storage starts signed in.
func (s *Server) SignUp(ctx context.Context, storage session.Storage, phone, firstName string) (*tg.User, error) {
	var user *tg.User

	err := s.Run(ctx, storage, func(api *tg.Client) error {
		sent, err := api.AuthSendCode(ctx, &tg.AuthSendCodeRequest{
			PhoneNumber: phone,
			APIID:       telegram.TestAppID,
			APIHash:     telegram.TestAppHash,
		})
		if err != nil {
			return errors.Wrap(err, "send code")
		}

		code, ok := sent.(*tg.AuthSentCode)
		if !ok {
			return errors.Errorf("unexpected %T", sent)
		}

		res, err := api.AuthSignUp(ctx, &tg.AuthSignUpRequest{
			PhoneNumber:   phone,
			PhoneCodeHash: code.PhoneCodeHash,
			FirstName:     firstName,
		})
		if err != nil {
			return errors.Wrap(err, "sign up")
		}

		auth, ok := res.(*tg.AuthAuthorization)
		if !ok {
			return errors.Errorf("unexpected %T", res)
		}

		user, ok = auth.User.(*tg.User)
		if !ok {
			return errors.Errorf("unexpected %T", auth.User)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return user, nil
}

// Account is a signed-up account of SignUpMany.
type Account struct {
	User    *tg.User
	Phone   string
	Session *session.StorageMemory
}

// SignUpMany registers n accounts, at most parallel at once, with phones
// from +1555000000.
func (s *Server) SignUpMany(ctx context.Context, n, parallel int) ([]Account, error) {
	if parallel <= 0 {
		parallel = 8
	}

	out := make([]Account, n)
	errs := make(chan error, n)
	sem := make(chan struct{}, parallel)

	var wg sync.WaitGroup

	for i := range out {
		wg.Add(1)

		go func() {
			defer wg.Done()

			sem <- struct{}{}
			defer func() { <-sem }()

			a := Account{Phone: fmt.Sprintf("+1555%06d", i), Session: &session.StorageMemory{}}

			u, err := s.SignUp(ctx, a.Session, a.Phone, fmt.Sprintf("Account %d", i))
			if err != nil {
				errs <- errors.Wrapf(err, "account %d", i)
				return
			}

			a.User = u
			out[i] = a
		}()
	}

	wg.Wait()
	close(errs)

	if err := <-errs; err != nil {
		return nil, err
	}

	return out, nil
}

// Proxy is what accounts of a group connect through and can lose
// together, like a SOCKS proxy or an IP address: every connection of a
// client with its options, to any address, goes through it.
type Proxy struct {
	srv *Server

	mux   sync.Mutex
	down  bool
	conns map[*proxyConn]struct{}
}

// Proxy returns a new proxy to the server.
func (s *Server) Proxy() *Proxy {
	p := &Proxy{srv: s, conns: map[*proxyConn]struct{}{}}
	s.tb.Cleanup(p.Down)

	return p
}

// ClientOptions returns the options of a client that connects through the
// proxy.
func (p *Proxy) ClientOptions(storage session.Storage) telegram.Options {
	opts := p.srv.ClientOptions(storage)
	opts.Resolver = dcs.Plain(dcs.PlainOptions{Dial: p.dial})

	return opts
}

// Down drops the connections through the proxy and refuses new ones until
// Up.
func (p *Proxy) Down() {
	p.mux.Lock()
	defer p.mux.Unlock()

	p.down = true

	for c := range p.conns {
		// Not c.Close: it takes the lock held here.
		_ = c.Conn.Close()
	}

	clear(p.conns)
}

// Up lets connections through again.
func (p *Proxy) Up() {
	p.mux.Lock()
	p.down = false
	p.mux.Unlock()
}

// errProxyDown is the dial error of a proxy that is down.
var errProxyDown = errors.New("teledtest: proxy is down")

func (p *Proxy) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	p.mux.Lock()
	down := p.down
	p.mux.Unlock()

	if down {
		return nil, errProxyDown
	}

	var d net.Dialer

	c, err := d.DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}

	p.mux.Lock()
	defer p.mux.Unlock()

	if p.down {
		_ = c.Close()
		return nil, errProxyDown
	}

	pc := &proxyConn{Conn: c, p: p}
	p.conns[pc] = struct{}{}

	return pc, nil
}

type proxyConn struct {
	net.Conn

	p *Proxy
}

func (c *proxyConn) Close() error {
	c.p.mux.Lock()
	delete(c.p.conns, c)
	c.p.mux.Unlock()

	return c.Conn.Close()
}
