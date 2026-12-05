// Package faults makes a teled server misbehave on purpose, for tests of
// clients that must survive Telegram's bad days: flood waits, slow or lost
// answers, frozen, banned and signed-out accounts.
//
// Faults are set per account (the user id of the caller) and apply to the
// requests of its sessions, after the Invoke* wrappers are unpacked. Rules
// of user 0 apply to every request, signed in or not.
//
//	f := faults.New()
//	srv := teledtest.NewMemory(t, teledtest.Options{Faults: f})
//	f.FloodWait(user.ID, "messages.sendMessage", 30*time.Second)
//	f.Freeze(other.ID, time.Now().Add(30*24*time.Hour))
package faults

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gotd/td/tgerr"
)

// All is the user whose rules apply to every request.
const All int64 = 0

// Rule is a fault of the requests of an account.
type Rule struct {
	// Method is the TL name of the method, e.g. "messages.sendMessage";
	// empty matches every method. A trailing '*' matches a prefix:
	// "messages.*".
	Method string
	// Delay holds the answer back, before Err or the result.
	Delay time.Duration
	// Err is returned instead of the result.
	Err *tgerr.Error
	// Drop leaves the request unanswered: the client times out.
	Drop bool
	// Times is how many requests the rule applies to; 0 is until removed.
	Times int
}

func (r *Rule) match(method string) bool {
	if p, ok := strings.CutSuffix(r.Method, "*"); ok {
		return strings.HasPrefix(method, p)
	}

	return r.Method == "" || r.Method == method
}

// Faults of a server. Safe for concurrent use; the zero value is not
// usable, call New.
type Faults struct {
	mux   sync.Mutex
	users map[int64]*account
	hits  map[string]int // "<user>/<method>" → faulted requests
}

type account struct {
	rules []*Rule
	// Freeze, by the dates of help.getAppConfig.
	frozenSince, frozenUntil time.Time
	appealURL                string
}

// New returns faults with none set.
func New() *Faults {
	return &Faults{users: map[int64]*account{}, hits: map[string]int{}}
}

func (f *Faults) user(id int64) *account {
	a, ok := f.users[id]
	if !ok {
		a = &account{}
		f.users[id] = a
	}

	return a
}

// Add adds a rule for the user and returns a function that removes it.
// Rules added later are checked first.
func (f *Faults) Add(user int64, r Rule) (remove func()) {
	rule := &r

	f.mux.Lock()
	a := f.user(user)
	a.rules = append([]*Rule{rule}, a.rules...)
	f.mux.Unlock()

	return func() {
		f.mux.Lock()
		defer f.mux.Unlock()

		a := f.user(user)
		for i, x := range a.rules {
			if x == rule {
				a.rules = append(a.rules[:i], a.rules[i+1:]...)
				return
			}
		}
	}
}

// FloodWait answers the method (see Rule.Method) with FLOOD_WAIT of d.
func (f *Faults) FloodWait(user int64, method string, d time.Duration) (remove func()) {
	sec := int(d.Round(time.Second) / time.Second)
	if sec < 1 {
		sec = 1
	}

	return f.Add(user, Rule{Method: method, Err: &tgerr.Error{
		Code: 420, Type: "FLOOD_WAIT", Argument: sec,
		Message: fmt.Sprintf("FLOOD_WAIT_%d", sec),
	}})
}

// frozenAllowed are what a frozen account may still call: reading its
// state, signing in and out, the app config that tells it is frozen.
var frozenAllowed = []string{"help.", "updates.", "auth.", "users.getUsers", "users.getFullUser", "account.getPassword"}

func frozenAllows(method string) bool {
	for _, p := range frozenAllowed {
		if strings.HasPrefix(method, p) {
			return true
		}
	}

	return false
}

// Freeze freezes the account, as Telegram does after spam reports: its
// app config gets freeze_since_date, freeze_until_date and
// freeze_appeal_url, and the methods that change something fail with 420
// FROZEN_METHOD_INVALID.
func (f *Faults) Freeze(user int64, until time.Time) {
	f.mux.Lock()
	defer f.mux.Unlock()

	a := f.user(user)
	a.frozenSince, a.frozenUntil, a.appealURL = time.Now(), until, "https://t.me/SpamBot"
}

// Unfreeze ends the freeze, as a successful appeal does.
func (f *Faults) Unfreeze(user int64) {
	f.mux.Lock()
	defer f.mux.Unlock()

	a := f.user(user)
	a.frozenSince, a.frozenUntil, a.appealURL = time.Time{}, time.Time{}, ""
}

// Ban answers every request of the account with 401 USER_DEACTIVATED_BAN.
func (f *Faults) Ban(user int64) (remove func()) {
	return f.Add(user, Rule{Err: tgerr.New(401, "USER_DEACTIVATED_BAN")})
}

// Revoke answers every request of the account with 401
// AUTH_KEY_UNREGISTERED, as after the session was terminated elsewhere.
func (f *Faults) Revoke(user int64) (remove func()) {
	return f.Add(user, Rule{Err: tgerr.New(401, "AUTH_KEY_UNREGISTERED")})
}

// Clear removes every fault of the user, freeze included.
func (f *Faults) Clear(user int64) {
	f.mux.Lock()
	defer f.mux.Unlock()

	delete(f.users, user)
}

// Hits returns how many requests of the user to the method were faulted;
// an empty method counts all of them.
func (f *Faults) Hits(user int64, method string) int {
	f.mux.Lock()
	defer f.mux.Unlock()

	if method != "" {
		return f.hits[fmt.Sprintf("%d/%s", user, method)]
	}

	prefix := fmt.Sprintf("%d/", user)
	n := 0

	for k, v := range f.hits {
		if strings.HasPrefix(k, prefix) {
			n += v
		}
	}

	return n
}

// Freeze is the freeze of an account, as its app config shows it.
type Freeze struct {
	Since, Until time.Time
	AppealURL    string
}

// FreezeState returns the freeze of the user, if it is frozen.
func (f *Faults) FreezeState(user int64) (Freeze, bool) {
	if f == nil {
		return Freeze{}, false
	}

	f.mux.Lock()
	defer f.mux.Unlock()

	a, found := f.users[user]
	if !found || a.frozenSince.IsZero() {
		return Freeze{}, false
	}

	return Freeze{Since: a.frozenSince, Until: a.frozenUntil, AppealURL: a.appealURL}, true
}

// Result is what Apply decided for a request.
type Result struct {
	// Err is returned to the client instead of handling the request.
	Err error
	// Drop leaves the request unanswered.
	Drop bool
}

// Apply finds the fault of a request of the user (0 if not signed in) to
// the method, waits for its delay and returns what to do. A nil Faults
// does nothing.
func (f *Faults) Apply(ctx context.Context, user int64, method string) Result {
	if f == nil {
		return Result{}
	}

	var (
		delay time.Duration
		res   Result
	)

	ids := []int64{user}
	if user != All {
		ids = append(ids, All)
	}

	f.mux.Lock()
	for _, id := range ids {
		a, ok := f.users[id]
		if !ok {
			continue
		}

		if r := a.take(method); r != nil {
			delay, res = r.Delay, Result{Drop: r.Drop}
			if r.Err != nil {
				res.Err = r.Err
			}

			f.hits[fmt.Sprintf("%d/%s", user, method)]++

			break
		}

		if id != All && !a.frozenSince.IsZero() && !frozenAllows(method) {
			res.Err = tgerr.New(420, "FROZEN_METHOD_INVALID")
			f.hits[fmt.Sprintf("%d/%s", user, method)]++

			break
		}
	}
	f.mux.Unlock()

	if delay > 0 {
		t := time.NewTimer(delay)
		defer t.Stop()

		select {
		case <-ctx.Done():
			return Result{Err: ctx.Err()}
		case <-t.C:
		}
	}

	return res
}

// take returns the first rule matching the method and counts it.
func (a *account) take(method string) *Rule {
	for i, r := range a.rules {
		if !r.match(method) {
			continue
		}

		if r.Times > 0 {
			r.Times--
			if r.Times == 0 {
				a.rules = append(a.rules[:i], a.rules[i+1:]...)
			}
		}

		return r
	}

	return nil
}
