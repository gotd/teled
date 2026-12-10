package teled

import (
	"errors"
	"time"
)

// ErrPollClosed is returned when voting in a closed poll.
var ErrPollClosed = errors.New("poll closed")

// Poll is the poll of a message, from the perspective of one viewer.
type Poll struct {
	Question     string   `json:"question"`
	Answers      []string `json:"answers"`
	Multiple     bool     `json:"multiple,omitempty"`      // several answers per voter
	Quiz         bool     `json:"quiz,omitempty"`          // one answer is correct
	PublicVoters bool     `json:"public_voters,omitempty"` // who voted is visible
	Correct      int      `json:"correct,omitempty"`       // the correct answer of a quiz
	Solution     string   `json:"solution,omitempty"`      // shown after answering a quiz

	Closed bool       `json:"-"`
	Votes  []PollVote `json:"-"` // newest first
}

// PollVote is one user's vote for one answer.
type PollVote struct {
	UserID int64
	Option int // index into Answers
	Date   time.Time
	My     bool // the vote is the viewer's
}

// Voted reports whether the viewer has voted.
func (p *Poll) Voted() bool {
	for _, v := range p.Votes {
		if v.My {
			return true
		}
	}

	return false
}
