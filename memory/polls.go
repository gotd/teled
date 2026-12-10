package memory

import (
	"context"
	"slices"
	"time"

	"github.com/gotd/teled"
)

// memPoll is the poll of a message.
type memPoll struct {
	p     teled.Poll // the definition and Closed
	votes []memVote
}

type memVote struct {
	userID int64
	option int
	date   time.Time
}

func newPoll(p *teled.Poll) *memPoll {
	if p == nil {
		return nil
	}

	return &memPoll{p: *p}
}

// view returns the poll as self sees it, votes newest first.
func (p *memPoll) view(self int64) *teled.Poll {
	out := p.p
	out.Answers = slices.Clone(p.p.Answers)
	out.Votes = nil

	for i := len(p.votes) - 1; i >= 0; i-- {
		v := p.votes[i]
		out.Votes = append(out.Votes, teled.PollVote{UserID: v.userID, Option: v.option, Date: v.date, My: v.userID == self})
	}

	return &out
}

// Vote replaces userID's votes in a poll.
func (d *DB) Vote(_ context.Context, globalID, userID int64, options []int) ([]int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	m, ok := d.messages[globalID]
	if !ok || m.deleted || m.poll == nil {
		return nil, teled.ErrMessageID
	}

	if m.poll.p.Closed {
		return nil, teled.ErrPollClosed
	}

	m.poll.votes = slices.DeleteFunc(m.poll.votes, func(v memVote) bool { return v.userID == userID })
	now := time.Now()

	for _, o := range options {
		m.poll.votes = append(m.poll.votes, memVote{userID: userID, option: o, date: now})
	}

	return d.holders(m, userID), nil
}

// ClosePoll closes a poll.
func (d *DB) ClosePoll(_ context.Context, globalID, userID int64) ([]int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()

	m, ok := d.messages[globalID]
	if !ok || m.deleted || m.poll == nil {
		return nil, teled.ErrMessageID
	}

	m.poll.p.Closed = true

	return d.holders(m, userID), nil
}

// holders returns the users other than self with a copy of a message, none
// for a channel. Caller holds mu.
func (d *DB) holders(m *memMessage, self int64) []int64 {
	var out []int64

	for _, rc := range d.copies(self, m) {
		out = append(out, rc.UserID)
	}

	return out
}
