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

// folders returns the dialogs messages.getDialogs lists as peer key (a user
// id, or the negated id of a group) -> folder id, for a folder or, when folder is negative, without folder_id.
func folders(ctx context.Context, t *testing.T, api *tg.Client, folder int) map[int64]int {
	t.Helper()

	req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: 100}
	if folder >= 0 {
		req.SetFolderID(folder)
	}

	r, err := api.MessagesGetDialogs(ctx, req)
	require.NoError(t, err)

	m, ok := r.AsModified()
	require.True(t, ok)

	out := map[int64]int{}

	for _, d := range m.GetDialogs() {
		d := d.(*tg.Dialog)
		switch p := d.Peer.(type) {
		case *tg.PeerUser:
			out[p.UserID] = d.FolderID
		case *tg.PeerChat:
			out[-p.ChatID] = d.FolderID
		}
	}

	return out
}

func archive(ctx context.Context, api *tg.Client, u *tg.User, folder int) (tg.UpdatesClass, error) {
	return api.FoldersEditPeerFolders(ctx, []tg.InputFolderPeer{{Peer: inputUser(u), FolderID: folder}})
}

// folderUpdates returns the updateFolderPeers of the difference since state.
func folderUpdates(ctx context.Context, t *testing.T, api *tg.Client, state *tg.UpdatesState) []*tg.UpdateFolderPeers {
	t.Helper()

	var out []*tg.UpdateFolderPeers

	for _, u := range otherUpdates(ctx, t, api, state) {
		if u, ok := u.(*tg.UpdateFolderPeers); ok {
			out = append(out, u)
		}
	}

	return out
}

func TestArchive(t *testing.T) {
	backends(t, func(t *testing.T, srv *teledtest.Server) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		from, to, biba, boba := dm(ctx, t, srv, 2)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: &tg.InputPeerSelf{}, Message: "note", RandomID: 50,
			})

			return err
		}))

		state := getState(ctx, t, srv, to)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			r, err := archive(ctx, api, biba, 1)
			require.NoError(t, err)

			upd, ok := r.(*tg.Updates)
			require.True(t, ok, "%T", r)
			require.Len(t, upd.Updates, 1)

			u, ok := upd.Updates[0].(*tg.UpdateFolderPeers)
			require.True(t, ok, "%T", upd.Updates[0])
			require.Equal(t, []tg.FolderPeer{{Peer: &tg.PeerUser{UserID: biba.ID}, FolderID: 1}}, u.FolderPeers)
			require.Equal(t, 1, u.PtsCount)

			_, err = archive(ctx, api, biba, 2)
			require.True(t, tgerr.Is(err, "FOLDER_ID_INVALID"), "%v", err)

			require.Equal(t, map[int64]int{boba.ID: 0}, folders(ctx, t, api, -1), "the main list")
			require.Equal(t, map[int64]int{boba.ID: 0}, folders(ctx, t, api, 0))
			require.Equal(t, map[int64]int{biba.ID: 1}, folders(ctx, t, api, 1))

			pd, err := api.MessagesGetPeerDialogs(ctx, []tg.InputDialogPeerClass{
				&tg.InputDialogPeer{Peer: inputUser(biba)},
			})
			require.NoError(t, err)
			require.Equal(t, 1, pd.Dialogs[0].(*tg.Dialog).FolderID)

			// The move replays.
			moves := folderUpdates(ctx, t, api, state)
			require.Len(t, moves, 1)
			require.Equal(t, u.FolderPeers, moves[0].FolderPeers)
			require.Equal(t, u.Pts, moves[0].Pts)

			return nil
		}))

		state = getState(ctx, t, srv, to)
		updates := listen(ctx, t, srv, to)

		// Biba archives Boba too, then writes to him: his own message keeps
		// the chat archived for him, but brings it back for Boba.
		require.NoError(t, srv.Run(ctx, from, func(api *tg.Client) error {
			if _, err := archive(ctx, api, boba, 1); err != nil {
				return err
			}

			_, err := api.MessagesSendMessage(ctx, &tg.MessagesSendMessageRequest{
				Peer: inputUser(boba), Message: "m3", RandomID: 3,
			})
			require.NoError(t, err)
			require.Equal(t, map[int64]int{boba.ID: 1}, folders(ctx, t, api, 1))

			return nil
		}))

		pushed := next[*tg.UpdateFolderPeers](t, updates)
		require.Equal(t, []tg.FolderPeer{{Peer: &tg.PeerUser{UserID: biba.ID}, FolderID: 0}}, pushed.FolderPeers)

		require.NoError(t, srv.Run(ctx, to, func(api *tg.Client) error {
			require.Equal(t, map[int64]int{biba.ID: 0, boba.ID: 0}, folders(ctx, t, api, -1))
			require.Empty(t, folders(ctx, t, api, 1))

			moves := folderUpdates(ctx, t, api, state)
			require.Len(t, moves, 1)
			require.Equal(t, pushed, moves[0])

			return nil
		}))
	})
}
