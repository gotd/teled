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

// counts renders reaction results as emoji -> count, with a "*" suffix on the
// viewer's own choice.
func counts(t *testing.T, r tg.MessageReactions) map[string]int {
	t.Helper()

	out := map[string]int{}

	for _, c := range r.Results {
		e, ok := c.Reaction.(*tg.ReactionEmoji)
		require.True(t, ok, "%T", c.Reaction)

		key := e.Emoticon
		if _, chosen := c.GetChosenOrder(); chosen {
			key += "*"
		}

		out[key] = c.Count
	}

	return out
}

func react(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, id int, emoji ...string) (tg.UpdatesClass, error) {
	req := &tg.MessagesSendReactionRequest{Peer: peer, MsgID: id, Reaction: []tg.ReactionClass{}}
	for _, e := range emoji {
		req.Reaction = append(req.Reaction, &tg.ReactionEmoji{Emoticon: e})
	}

	return api.MessagesSendReaction(ctx, req)
}

func TestReactions(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		// Boba's note to himself shifts his ids: Biba's m3 is Boba's 4.
		from, to, biba, boba := dm(ctx, t, srv, 2)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: &tg.InputPeerSelf{}, Message: "note", RandomID: 50,
			})

			return err
		}))

		state := getState(ctx, t, srv, to)

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(boba), Message: "m3", RandomID: 3,
			})
			require.NoError(t, err)

			r, err := react(ctx, api, inputUser(boba), 3, "👍")
			require.NoError(t, err)

			upd, ok := r.(*tg.Updates)
			require.True(t, ok, "%T", r)
			require.Len(t, upd.Updates, 1)

			u, ok := upd.Updates[0].(*tg.UpdateMessageReactions)
			require.True(t, ok, "%T", upd.Updates[0])
			require.Equal(t, &tg.PeerUser{UserID: boba.ID}, u.Peer)
			require.Equal(t, 3, u.MsgID)
			require.Equal(t, map[string]int{"👍*": 1}, counts(t, u.Reactions))
			require.True(t, u.Reactions.CanSeeList)
			require.Len(t, u.Reactions.RecentReactions, 1)
			require.Equal(t, &tg.PeerUser{UserID: biba.ID}, u.Reactions.RecentReactions[0].PeerID)
			require.True(t, u.Reactions.RecentReactions[0].My)

			// Errors.
			_, err = react(ctx, api, inputUser(boba), 3, "🦖")
			require.True(t, tgerr.Is(err, "REACTION_INVALID"), "%v", err)
			_, err = api.MessagesSendReaction(ctx, &tg.MessagesSendReactionRequest{
				Peer: inputUser(boba), MsgID: 3,
				Reaction: []tg.ReactionClass{&tg.ReactionCustomEmoji{DocumentID: 1}},
			})
			require.True(t, tgerr.Is(err, "REACTION_INVALID"), "%v", err)
			_, err = react(ctx, api, inputUser(boba), 3, "👍", "❤")
			require.True(t, tgerr.Is(err, "REACTIONS_TOO_MANY"), "%v", err)
			_, err = react(ctx, api, inputUser(boba), 100, "👍")
			require.True(t, tgerr.Is(err, "MESSAGE_ID_INVALID"), "%v", err)

			// The list of available reactions offers it and is cacheable.
			av, err := api.MessagesGetAvailableReactions(ctx, 0)
			require.NoError(t, err)

			list, ok := av.(*tg.MessagesAvailableReactions)
			require.True(t, ok, "%T", av)
			require.Equal(t, "👍", list.Reactions[0].Reaction)

			av, err = api.MessagesGetAvailableReactions(ctx, list.Hash)
			require.NoError(t, err)
			require.IsType(t, &tg.MessagesAvailableReactionsNotModified{}, av)

			return nil
		}))

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			// Boba sees Biba's reaction on his own id, in history, search and
			// the difference.
			m := last(ctx, t, api, inputUser(biba))
			require.Equal(t, 4, m.ID)

			rs, ok := m.GetReactions()
			require.True(t, ok)
			require.Equal(t, map[string]int{"👍": 1}, counts(t, rs))
			require.False(t, rs.RecentReactions[0].My)

			found, err := api.MessagesSearch(ctx, &tg.MessagesSearchRequest{
				Peer: inputUser(biba), Q: "m3", Filter: &tg.InputMessagesFilterEmpty{}, Limit: 10,
			})
			require.NoError(t, err)

			fm, ok := found.AsModified()
			require.True(t, ok)
			require.Len(t, fm.GetMessages(), 1)

			_, ok = fm.GetMessages()[0].(*tg.Message).GetReactions()
			require.True(t, ok)

			diff, err := api.UpdatesGetDifference(ctx, &tg.UpdatesGetDifferenceRequest{
				Pts: state.Pts, Date: state.Date, Qts: state.Qts,
			})
			require.NoError(t, err)

			d, ok := diff.(*tg.UpdatesDifference)
			require.True(t, ok, "%T", diff)
			require.Len(t, d.NewMessages, 1)

			_, ok = d.NewMessages[0].(*tg.Message).GetReactions()
			require.True(t, ok)

			// A new reaction of Boba's replaces his old one.
			r, err := react(ctx, api, inputUser(biba), 4, "❤")
			require.NoError(t, err)
			require.Equal(t, map[string]int{"👍": 1, "❤*": 1},
				counts(t, r.(*tg.Updates).Updates[0].(*tg.UpdateMessageReactions).Reactions))

			r, err = react(ctx, api, inputUser(biba), 4, "👍")
			require.NoError(t, err)

			u := r.(*tg.Updates).Updates[0].(*tg.UpdateMessageReactions)
			require.Equal(t, 4, u.MsgID)
			require.Equal(t, map[string]int{"👍*": 2}, counts(t, u.Reactions))
			require.Len(t, u.Reactions.RecentReactions, 2)
			require.Equal(t, &tg.PeerUser{UserID: boba.ID}, u.Reactions.RecentReactions[0].PeerID, "newest first")

			return nil
		}))

		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			r, err := api.MessagesGetMessagesReactions(ctx, &tg.MessagesGetMessagesReactionsRequest{
				Peer: inputUser(boba), ID: []int{3, 1, 100},
			})
			require.NoError(t, err)

			upd := r.(*tg.Updates).Updates
			require.Len(t, upd, 2, "the unknown id is skipped")

			got := upd[0].(*tg.UpdateMessageReactions)
			require.Equal(t, 3, got.MsgID)
			require.Equal(t, map[string]int{"👍*": 2}, counts(t, got.Reactions))
			require.Equal(t, 1, upd[1].(*tg.UpdateMessageReactions).MsgID)
			require.Empty(t, upd[1].(*tg.UpdateMessageReactions).Reactions.Results)

			// An empty list takes Biba's reaction back.
			r, err = react(ctx, api, inputUser(boba), 3)
			require.NoError(t, err)
			require.Equal(t, map[string]int{"👍": 1},
				counts(t, r.(*tg.Updates).Updates[0].(*tg.UpdateMessageReactions).Reactions))

			return nil
		}))

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			rs, ok := last(ctx, t, api, inputUser(biba)).GetReactions()
			require.True(t, ok)
			require.Equal(t, map[string]int{"👍*": 1}, counts(t, rs))

			return nil
		}))
	})
}
