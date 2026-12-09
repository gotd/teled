package rpc

import (
	"context"
	"time"

	"github.com/gotd/td/tg"

	"github.com/gotd/teled"
)

const differenceLimit = 1000

// updatesGetState returns the caller's current update state.
func (h *Handler) updatesGetState(ctx context.Context) (*tg.UpdatesState, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	st, err := h.db.GetState(ctx, caller.ID)
	if err != nil {
		return nil, h.internal(ctx, "get state", err)
	}

	return tgState(st), nil
}

// updatesGetDifference returns updates newer than the client's pts.
func (h *Handler) updatesGetDifference(ctx context.Context, req *tg.UpdatesGetDifferenceRequest) (tg.UpdatesDifferenceClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	entries, currentPts, err := h.db.GetDifference(ctx, caller.ID, req.Pts, differenceLimit)
	if err != nil {
		return nil, h.internal(ctx, "get difference", err)
	}

	if len(entries) == 0 {
		return &tg.UpdatesDifferenceEmpty{Date: int(time.Now().Unix()), Seq: 0}, nil
	}

	var (
		newMessages  []tg.MessageClass
		otherUpdates []tg.UpdateClass
		e            = newEntities()
	)

	for _, en := range entries {
		switch en.Type {
		case teled.UpdateNew:
			if msg, ok := h.messageByGlobal(ctx, caller.ID, en); ok {
				newMessages = append(newMessages, messageOf(msg))
				e.message(msg)
			}
		case teled.UpdateEdit:
			if msg, ok := h.messageByGlobal(ctx, caller.ID, en); ok {
				otherUpdates = append(otherUpdates, &tg.UpdateEditMessage{
					Message: messageOf(msg), Pts: en.Pts, PtsCount: en.PtsCount,
				})
				e.message(msg)
			}
		case teled.UpdateDelete:
			ids := teled.DecodeDeleted(en.Extra)
			msgIDs := make([]int, len(ids))

			for i, id := range ids {
				msgIDs[i] = int(id)
			}

			otherUpdates = append(otherUpdates, &tg.UpdateDeleteMessages{
				Messages: msgIDs, Pts: en.Pts, PtsCount: en.PtsCount,
			})
		case teled.UpdateReadInbox:
			peer, maxID := teled.DecodeRead(en.Extra)
			e.peer(peer)

			inbox := &tg.UpdateReadHistoryInbox{
				Peer: tgPeer(peer), MaxID: int(maxID), Pts: en.Pts, PtsCount: en.PtsCount,
			}
			inbox.SetFlags()
			otherUpdates = append(otherUpdates, inbox)
		case teled.UpdatePin:
			peer, ids, pinned := teled.DecodePinned(en.Extra)
			e.peer(peer)

			otherUpdates = append(otherUpdates, pinnedUpdate(peer, ids, pinned, en.Pts, en.PtsCount))
		case teled.UpdateFolder:
			peers := teled.DecodeFolders(en.Extra)
			for _, p := range peers {
				e.peer(p.Peer)
			}

			otherUpdates = append(otherUpdates, folderUpdate(peers, en.Pts, en.PtsCount))
		case teled.UpdateReadOutbox:
			peer, maxID := teled.DecodeRead(en.Extra)
			e.peer(peer)

			otherUpdates = append(otherUpdates, &tg.UpdateReadHistoryOutbox{
				Peer: tgPeer(peer), MaxID: int(maxID), Pts: en.Pts, PtsCount: en.PtsCount,
			})
		}
	}

	users, chats, err := h.resolve(ctx, caller.ID, e)
	if err != nil {
		return nil, h.internal(ctx, "difference entities", err)
	}

	return &tg.UpdatesDifference{
		NewMessages:  newMessages,
		OtherUpdates: otherUpdates,
		Users:        users,
		Chats:        chats,
		State:        *tgState(teled.State{Pts: currentPts, Date: time.Now()}),
	}, nil
}

func (h *Handler) messageByGlobal(ctx context.Context, self int64, e teled.UpdateLogEntry) (teled.Message, bool) {
	if e.GlobalID == nil {
		return teled.Message{}, false
	}

	msg, ok, err := h.db.MessageByGlobal(ctx, self, *e.GlobalID)
	if err != nil || !ok {
		return teled.Message{}, false
	}

	return msg, true
}

func tgState(st teled.State) *tg.UpdatesState {
	return &tg.UpdatesState{
		Pts:         st.Pts,
		Qts:         st.Qts,
		Seq:         st.Seq,
		Date:        int(st.Date.Unix()),
		UnreadCount: st.UnreadCount,
	}
}
