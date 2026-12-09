package rpc

import (
	"context"
	"time"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

// foldersEditPeerFolders moves the caller's DMs between the main list
// (folder 0) and the archive (folder 1).
func (h *Handler) foldersEditPeerFolders(ctx context.Context, folderPeers []tg.InputFolderPeer) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	// Check everything first, so a bad entry moves nothing.
	peers := make([]teled.FolderPeer, 0, len(folderPeers))
	e := newEntities()

	for _, fp := range folderPeers {
		if fp.FolderID != teled.FolderMain && fp.FolderID != teled.FolderArchive {
			return nil, tgerr.New(400, "FOLDER_ID_INVALID")
		}

		peer, err := h.resolvePeer(ctx, caller, fp.Peer)
		if err != nil {
			return nil, err
		}

		peers = append(peers, teled.FolderPeer{Peer: peer.key, FolderID: fp.FolderID})
		e.peer(peer.key)
	}

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "folder entities", err)
	}

	out := &tg.Updates{Users: users, Chats: chats, Date: int(time.Now().Unix())}
	if len(peers) == 0 {
		return out, nil
	}

	pts, err := h.db.EditPeerFolders(ctx, caller.ID, peers)
	if err != nil {
		return nil, h.internal(ctx, "edit peer folders", err)
	}

	out.Updates = []tg.UpdateClass{folderUpdate(peers, pts, len(peers))}

	return out, nil
}

// folderUpdate builds the updateFolderPeers of dialogs moved between folders.
func folderUpdate(peers []teled.FolderPeer, pts, ptsCount int) *tg.UpdateFolderPeers {
	u := &tg.UpdateFolderPeers{Pts: pts, PtsCount: ptsCount}
	for _, p := range peers {
		u.FolderPeers = append(u.FolderPeers, tg.FolderPeer{
			Peer:     tgPeer(p.Peer),
			FolderID: p.FolderID,
		})
	}

	return u
}
