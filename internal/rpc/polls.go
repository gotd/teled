package rpc

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const (
	pollMinAnswers  = 2
	pollMaxAnswers  = 12
	pollRecentLimit = 3
)

// pollOf validates the poll of messages.sendMedia. A broadcast channel
// cannot show who voted.
func pollOf(in *tg.InputMediaPoll, broadcast bool) (*teled.Poll, error) {
	src := in.Poll
	p := &teled.Poll{
		Question: strings.TrimSpace(src.Question.Text), Multiple: src.MultipleChoice, Quiz: src.Quiz,
		PublicVoters: src.PublicVoters, Solution: in.Solution,
	}

	if p.Question == "" {
		return nil, tgerr.New(400, "POLL_QUESTION_INVALID")
	}

	if len(src.Answers) < pollMinAnswers || len(src.Answers) > pollMaxAnswers {
		return nil, tgerr.New(400, "POLL_ANSWERS_INVALID")
	}

	for _, a := range src.Answers {
		var text string

		switch a := a.(type) {
		case *tg.PollAnswer:
			text = a.Text.Text
		case *tg.InputPollAnswer:
			text = a.Text.Text
		}

		text = strings.TrimSpace(text)
		if text == "" {
			return nil, tgerr.New(400, "POLL_ANSWER_INVALID")
		}

		p.Answers = append(p.Answers, text)
	}

	if p.PublicVoters && broadcast {
		return nil, tgerr.New(400, "BROADCAST_PUBLIC_VOTERS_FORBIDDEN")
	}

	if p.Quiz {
		if p.Multiple || len(in.CorrectAnswers) != 1 || in.CorrectAnswers[0] < 0 || in.CorrectAnswers[0] >= len(p.Answers) {
			return nil, tgerr.New(400, "QUIZ_CORRECT_ANSWERS_EMPTY")
		}

		p.Correct = in.CorrectAnswers[0]
	}

	return p, nil
}

// pollOption is the option bytes of an answer: its index.
func pollOption(i int) []byte { return []byte(strconv.Itoa(i)) }

// pollMedia renders the poll of a message (globalID) for the viewer. The
// correct answer of a quiz and its solution show once the viewer answered
// or the poll is closed.
func pollMedia(globalID int64, p *teled.Poll) *tg.MessageMediaPoll {
	return &tg.MessageMediaPoll{Poll: tgPoll(globalID, p), Results: pollResults(p)}
}

func tgPoll(globalID int64, p *teled.Poll) tg.Poll {
	out := tg.Poll{
		ID: globalID, Closed: p.Closed, PublicVoters: p.PublicVoters, MultipleChoice: p.Multiple, Quiz: p.Quiz,
		Question: tg.TextWithEntities{Text: p.Question, Entities: []tg.MessageEntityClass{}},
	}

	for i, a := range p.Answers {
		ans := &tg.PollAnswer{Text: tg.TextWithEntities{Text: a, Entities: []tg.MessageEntityClass{}}, Option: pollOption(i)}
		ans.SetFlags()
		out.Answers = append(out.Answers, ans)
	}

	out.SetFlags()

	return out
}

func pollResults(p *teled.Poll) tg.PollResults {
	reveal := p.Closed || p.Voted()
	voters := map[int64]bool{}
	res := tg.PollResults{Results: make([]tg.PollAnswerVoters, len(p.Answers))}

	for i := range res.Results {
		res.Results[i].Option = pollOption(i)
		res.Results[i].SetVoters(0)
	}

	for _, v := range p.Votes {
		if v.Option < 0 || v.Option >= len(res.Results) {
			continue
		}

		r := &res.Results[v.Option]
		r.Voters++
		r.Chosen = r.Chosen || v.My

		if !voters[v.UserID] {
			voters[v.UserID] = true

			if p.PublicVoters && len(res.RecentVoters) < pollRecentLimit {
				res.RecentVoters = append(res.RecentVoters, &tg.PeerUser{UserID: v.UserID})
			}
		}
	}

	for i := range res.Results {
		res.Results[i].Correct = p.Quiz && reveal && i == p.Correct
		res.Results[i].SetFlags()
	}

	res.SetTotalVoters(len(voters))

	if p.Quiz && reveal && p.Solution != "" {
		res.SetSolution(p.Solution)
		res.SetSolutionEntities([]tg.MessageEntityClass{})
	}

	res.SetFlags()

	return res
}

// pollUpdate is the updateMessagePoll of a viewer's message.
func pollUpdate(m teled.Message) *tg.UpdateMessagePoll {
	u := &tg.UpdateMessagePoll{PollID: m.GlobalID, Results: pollResults(m.Poll)}
	u.SetPeer(tgPeer(m.Peer))
	u.SetMsgID(int(m.LocalID))
	u.SetPoll(tgPoll(m.GlobalID, m.Poll))
	u.SetFlags()

	return u
}

// peerMessage returns a message of a conversation as userID sees it.
func (h *Handler) peerMessage(ctx context.Context, userID int64, p peerRef, id int64) (teled.Message, bool, error) {
	if p.isChannel {
		if err := p.readable(); err != nil {
			return teled.Message{}, false, err
		}

		m, ok := h.channelMessage(ctx, userID, p.channel.ID, id)

		return m, ok, nil
	}

	m, ok, err := h.db.MessageByLocal(ctx, userID, id)
	if err != nil {
		return teled.Message{}, false, h.internal(ctx, "message", err)
	}

	return m, ok && m.Peer == p.key, nil
}

// pollMessage resolves the message with a poll that a request names.
func (h *Handler) pollMessage(ctx context.Context, in tg.InputPeerClass, id int) (teled.User, peerRef, teled.Message, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return teled.User{}, peerRef{}, teled.Message{}, err
	}

	p, err := h.resolvePeer(ctx, caller, in)
	if err != nil {
		return teled.User{}, peerRef{}, teled.Message{}, err
	}

	m, ok, err := h.peerMessage(ctx, caller.ID, p, int64(id))
	if err != nil {
		return teled.User{}, peerRef{}, teled.Message{}, err
	}

	if !ok || m.Poll == nil {
		return teled.User{}, peerRef{}, teled.Message{}, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	return caller, p, m, nil
}

// pollChanged pushes the poll of a message to everyone else who has it and
// returns the caller's update.
func (h *Handler) pollChanged(
	ctx context.Context, caller teled.User, p peerRef, id, globalID int64, others []int64,
) (tg.UpdatesClass, error) {
	date := int(time.Now().Unix())
	update := func(userID int64, m teled.Message, ok bool) (*tg.Updates, bool) {
		if !ok || m.Poll == nil {
			return nil, false
		}

		u, err := h.updatesFor(ctx, userID, date, []teled.Message{m}, pollUpdate(m))

		return u, err == nil
	}

	if p.isChannel {
		h.pushChannel(ctx, p.channel.ID, caller.ID, func(userID int64) (*tg.Updates, bool) {
			m, ok := h.channelMessage(ctx, userID, p.channel.ID, id)
			return update(userID, m, ok)
		})
	} else {
		for _, userID := range others {
			m, ok, err := h.db.MessageByGlobal(ctx, userID, globalID)
			if err != nil || !ok || m.Poll == nil {
				continue
			}

			e := newEntities()
			e.message(m)
			h.pushWith(ctx, userID, date, e, pollUpdate(m))
		}
	}

	m, ok, err := h.peerMessage(ctx, caller.ID, p, id)
	if err != nil {
		return nil, err
	}

	u, ok := update(caller.ID, m, ok)
	if !ok {
		return nil, tgerr.New(400, "MESSAGE_ID_INVALID")
	}

	return u, nil
}

// messagesSendVote replaces the caller's answers to a poll; no options
// retract them, except in a quiz.
func (h *Handler) messagesSendVote(ctx context.Context, req *tg.MessagesSendVoteRequest) (tg.UpdatesClass, error) {
	caller, p, m, err := h.pollMessage(ctx, req.Peer, req.MsgID)
	if err != nil {
		return nil, err
	}

	if p.isChannel && !p.isMember {
		return nil, tgerr.New(400, "CHANNEL_PRIVATE")
	}

	poll := m.Poll
	if poll.Closed {
		return nil, tgerr.New(400, "MESSAGE_POLL_CLOSED")
	}

	options := make([]int, 0, len(req.Options))

	for _, o := range req.Options {
		i, err := strconv.Atoi(string(o))
		if err != nil || i < 0 || i >= len(poll.Answers) || slices.Contains(options, i) {
			return nil, tgerr.New(400, "OPTION_INVALID")
		}

		options = append(options, i)
	}

	switch {
	case len(options) > 1 && !poll.Multiple:
		return nil, tgerr.New(400, "OPTIONS_TOO_MUCH")
	case poll.Quiz && poll.Voted():
		return nil, tgerr.New(400, "REVOTE_NOT_ALLOWED")
	case len(options) == 0 && !poll.Voted():
		return nil, tgerr.New(400, "OPTIONS_EMPTY")
	}

	others, err := h.db.Vote(ctx, m.GlobalID, caller.ID, options)
	if errors.Is(err, teled.ErrPollClosed) {
		return nil, tgerr.New(400, "MESSAGE_POLL_CLOSED")
	}

	if err != nil {
		return nil, h.internal(ctx, "vote", err)
	}

	return h.pollChanged(ctx, caller, p, m.LocalID, m.GlobalID, others)
}

// messagesGetPollResults returns the current results of a poll as an
// updateMessagePoll.
func (h *Handler) messagesGetPollResults(ctx context.Context, req *tg.MessagesGetPollResultsRequest) (tg.UpdatesClass, error) {
	caller, _, m, err := h.pollMessage(ctx, req.Peer, req.MsgID)
	if err != nil {
		return nil, err
	}

	u, err := h.updatesFor(ctx, caller.ID, int(time.Now().Unix()), []teled.Message{m}, pollUpdate(m))
	if err != nil {
		return nil, h.internal(ctx, "poll entities", err)
	}

	return u, nil
}

// closePoll closes the poll of the caller's message, which
// messages.editMessage asks for with the poll's closed flag.
func (h *Handler) closePoll(ctx context.Context, req *tg.MessagesEditMessageRequest, media *tg.InputMediaPoll) (tg.UpdatesClass, error) {
	caller, p, m, err := h.pollMessage(ctx, req.Peer, req.ID)
	if err != nil {
		return nil, err
	}

	if !media.Poll.Closed {
		return nil, tgerr.New(400, "MEDIA_INVALID")
	}

	if m.FromUserID != caller.ID {
		return nil, tgerr.New(403, "MESSAGE_AUTHOR_REQUIRED")
	}

	if m.Poll.Closed {
		return nil, tgerr.New(400, "MESSAGE_NOT_MODIFIED")
	}

	others, err := h.db.ClosePoll(ctx, m.GlobalID, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "close poll", err)
	}

	return h.pollChanged(ctx, caller, p, m.LocalID, m.GlobalID, others)
}

// sendPoll sends a message with a poll.
func (h *Handler) sendPoll(
	ctx context.Context, caller teled.User, peer peerRef, req *tg.MessagesSendMediaRequest, in *tg.InputMediaPoll,
) (tg.UpdatesClass, error) {
	poll, err := pollOf(in, peer.isChannel && !peer.channel.Megagroup)
	if err != nil {
		return nil, err
	}

	if peer.isChannel {
		return h.sendChannel(ctx, caller, teled.ChannelOutgoing{
			ChannelID: peer.channel.ID, FromID: caller.ID, Text: req.Message, RandomID: req.RandomID, Poll: poll,
			ReplyToID: replyToID(req.ReplyTo), TopicID: replyTop(req.ReplyTo),
		})
	}

	sent, err := h.db.SendMessage(ctx, teled.Outgoing{
		FromID: caller.ID, PeerID: peer.key, Text: req.Message, RandomID: req.RandomID, Poll: poll,
		ReplyToLocalID: replyToID(req.ReplyTo),
	})
	if err != nil {
		return nil, h.internal(ctx, "send poll", err)
	}

	h.deliver(ctx, sent)

	return h.sentUpdates(ctx, caller.ID, sent, req.RandomID)
}
