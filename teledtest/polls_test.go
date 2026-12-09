package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled/teledtest"
)

// inputPoll builds the media of a poll with the given answers.
func inputPoll(question string, quiz bool, answers ...string) *tg.InputMediaPoll {
	p := tg.Poll{Question: tg.TextWithEntities{Text: question}, Quiz: quiz}

	for i, a := range answers {
		p.Answers = append(p.Answers, &tg.PollAnswer{Text: tg.TextWithEntities{Text: a}, Option: []byte{byte('a' + i)}})
	}

	p.SetFlags()

	return &tg.InputMediaPoll{Poll: p}
}

// pollOf returns the poll update of a response.
func pollOf(t *testing.T, res tg.UpdatesClass) *tg.UpdateMessagePoll {
	t.Helper()

	for _, u := range res.(*tg.Updates).Updates {
		if p, ok := u.(*tg.UpdateMessagePoll); ok {
			return p
		}
	}

	require.Fail(t, "no updateMessagePoll")

	return nil
}

// voters returns the vote counts of results and the chosen answers.
func voters(r tg.PollResults) (counts, chosen []int) {
	for i, a := range r.Results {
		counts = append(counts, a.Voters)
		if a.Chosen {
			chosen = append(chosen, i)
		}
	}

	return counts, chosen
}

func TestPolls(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		biba, boba, _, bobaUser := dm(ctx, t, srv, 0)
		bibaPush := listen(ctx, t, srv, biba)
		bobaPush := listen(ctx, t, srv, boba)

		chatID := createChat(ctx, t, srv, biba, "Компания", bobaUser)
		chat := &tg.InputPeerChat{ChatID: chatID}
		news := createChannel(ctx, t, srv, biba, "Новости", false)
		group := createChannel(ctx, t, srv, biba, "Обсуждение", true)
		groupPeer := inputPeerChannel(group)

		var pollID, quizID int

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			_, err := api.ChannelsInviteToChannel(ctx, &tg.ChannelsInviteToChannelRequest{
				Channel: inputChannel(group), Users: []tg.InputUserClass{&tg.InputUser{UserID: bobaUser.ID, AccessHash: bobaUser.AccessHash}},
			})
			require.NoError(t, err)

			for _, bad := range []struct {
				peer  tg.InputPeerClass
				media *tg.InputMediaPoll
				err   string
			}{
				{chat, inputPoll("", false, "a", "b"), "POLL_QUESTION_INVALID"},
				{chat, inputPoll("?", false, "a"), "POLL_ANSWERS_INVALID"},
				{chat, inputPoll("?", true, "a", "b"), "QUIZ_CORRECT_ANSWERS_EMPTY"},
				{inputPeerChannel(news), func() *tg.InputMediaPoll {
					p := inputPoll("?", false, "a", "b")
					p.Poll.PublicVoters = true

					return p
				}(), "BROADCAST_PUBLIC_VOTERS_FORBIDDEN"},
			} {
				_, err := api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{Peer: bad.peer, Media: bad.media, RandomID: 1})
				require.True(t, tgerr.Is(err, bad.err), "%s: %v", bad.err, err)
			}

			res, err := api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{
				Peer: chat, Media: inputPoll("Куда идём?", false, "Кино", "Парк", "Домой"), RandomID: 2,
			})
			require.NoError(t, err)

			pollID = sentID(t, res)
			media := res.(*tg.Updates).Updates[1].(*tg.UpdateNewMessage).Message.(*tg.Message).Media.(*tg.MessageMediaPoll)
			require.Equal(t, "Куда идём?", media.Poll.Question.Text)
			require.Len(t, media.Poll.Answers, 3)
			require.Zero(t, media.Results.TotalVoters)

			quiz := inputPoll("2+2?", true, "3", "4")
			quiz.CorrectAnswers = []int{1}
			quiz.Solution = "Арифметика"
			quiz.SetFlags()

			res, err = api.MessagesSendMedia(ctx, &tg.MessagesSendMediaRequest{Peer: groupPeer, Media: quiz, RandomID: 3})
			require.NoError(t, err)

			quizID = sentID(t, res)

			return nil
		}))

		// Boba votes in the group.
		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			var bobaPoll int

			for bobaPoll == 0 {
				u := next[*tg.UpdateNewMessage](t, bobaPush)
				if m, ok := u.Message.(*tg.Message); ok && m.Media != nil {
					bobaPoll = m.ID
				}
			}

			poll := bobaPoll
			opts := func(o ...string) [][]byte {
				var out [][]byte
				for _, s := range o {
					out = append(out, []byte(s))
				}

				return out
			}

			for _, bad := range []struct {
				options [][]byte
				err     string
			}{
				{opts("0", "1"), "OPTIONS_TOO_MUCH"},
				{opts("7"), "OPTION_INVALID"},
				{nil, "OPTIONS_EMPTY"},
			} {
				_, err := api.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: chat, MsgID: poll, Options: bad.options})
				require.True(t, tgerr.Is(err, bad.err), "%s: %v", bad.err, err)
			}

			res, err := api.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: chat, MsgID: poll, Options: opts("1")})
			require.NoError(t, err)

			counts, chosen := voters(pollOf(t, res).Results)
			require.Equal(t, []int{0, 1, 0}, counts)
			require.Equal(t, []int{1}, chosen)

			// The quiz shows the answer once answered, and takes no revote.
			r, err := api.MessagesGetPollResults(ctx, &tg.MessagesGetPollResultsRequest{Peer: groupPeer, MsgID: quizID})
			require.NoError(t, err)

			for _, a := range pollOf(t, r).Results.Results {
				require.False(t, a.Correct)
			}

			res, err = api.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: groupPeer, MsgID: quizID, Options: opts("0")})
			require.NoError(t, err)

			results := pollOf(t, res).Results
			require.True(t, results.Results[1].Correct)
			require.Equal(t, "Арифметика", results.Solution)

			_, err = api.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: groupPeer, MsgID: quizID, Options: opts("1")})
			require.True(t, tgerr.Is(err, "REVOTE_NOT_ALLOWED"), "%v", err)

			_, err = api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
				Peer: chat, ID: poll, Media: &tg.InputMediaPoll{Poll: tg.Poll{Closed: true}},
			})
			require.True(t, tgerr.Is(err, "MESSAGE_AUTHOR_REQUIRED"), "%v", err)

			return nil
		}))

		// Biba sees the vote, then closes the poll.
		u := next[*tg.UpdateMessagePoll](t, bibaPush)
		require.Equal(t, pollID, u.MsgID)
		counts, chosen := voters(u.Results)
		require.Equal(t, []int{0, 1, 0}, counts)
		require.Empty(t, chosen)

		require.NoError(t, srv.Run(ctx, biba, func(api *tg.Client) error {
			h, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: groupPeer, Limit: 10})
			require.NoError(t, err)

			quiz := postByID(t, h, quizID).Media.(*tg.MessageMediaPoll)
			require.Equal(t, 1, quiz.Results.TotalVoters)
			require.False(t, quiz.Results.Results[1].Correct, "Biba did not answer")

			closed := tg.Poll{Closed: true}
			closed.SetFlags()

			res, err := api.MessagesEditMessage(ctx, &tg.MessagesEditMessageRequest{
				Peer: chat, ID: pollID, Media: &tg.InputMediaPoll{Poll: closed},
			})
			require.NoError(t, err)
			require.True(t, pollOf(t, res).Poll.Closed)

			return nil
		}))

		closed := next[*tg.UpdateMessagePoll](t, bobaPush)
		require.True(t, closed.Poll.Closed)

		require.NoError(t, srv.Run(ctx, boba, func(api *tg.Client) error {
			_, err := api.MessagesSendVote(ctx, &tg.MessagesSendVoteRequest{Peer: chat, MsgID: closed.MsgID, Options: [][]byte{[]byte("0")}})
			require.True(t, tgerr.Is(err, "MESSAGE_POLL_CLOSED"), "%v", err)

			return nil
		}))
	})
}
