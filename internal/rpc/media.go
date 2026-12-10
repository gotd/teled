package rpc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"

	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"

	"github.com/gotd/teled"
)

const maxPartSize = 512 * 1024

func (h *Handler) requireStore() error {
	if h.store == nil {
		return tgerr.New(500, "NOT_IMPLEMENTED")
	}

	return nil
}

// uploadSaveFilePart stages a small-file upload part.
func (h *Handler) uploadSaveFilePart(ctx context.Context, req *tg.UploadSaveFilePartRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	if len(req.Bytes) == 0 || len(req.Bytes) > maxPartSize {
		return false, tgerr.New(400, "FILE_PART_INVALID")
	}

	h.staging.file(stagingKey{caller.ID, req.FileID}).put(req.FilePart, req.Bytes)

	return true, nil
}

// uploadSaveBigFilePart stages a big-file upload part.
func (h *Handler) uploadSaveBigFilePart(ctx context.Context, req *tg.UploadSaveBigFilePartRequest) (bool, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return false, err
	}

	if len(req.Bytes) == 0 || len(req.Bytes) > maxPartSize {
		return false, tgerr.New(400, "FILE_PART_INVALID")
	}

	h.staging.file(stagingKey{caller.ID, req.FileID}).put(req.FilePart, req.Bytes)

	return true, nil
}

// messagesSendMedia assembles a staged photo upload, stores it, and sends it as
// a DM. The media is returned in the response updates.
func (h *Handler) messagesSendMedia(ctx context.Context, req *tg.MessagesSendMediaRequest) (tg.UpdatesClass, error) {
	caller, err := h.requireCaller(ctx)
	if err != nil {
		return nil, err
	}

	peer, err := h.resolvePeer(ctx, caller, req.Peer)
	if err != nil {
		return nil, err
	}

	if peer.isChannel {
		if err := peer.writable(); err != nil {
			return nil, err
		}
	}

	if poll, ok := req.Media.(*tg.InputMediaPoll); ok {
		return h.sendPoll(ctx, caller, peer, req, poll)
	}

	if err := h.requireStore(); err != nil {
		return nil, err
	}

	fileID, ok := uploadedFileID(req.Media)
	if !ok {
		return nil, tgerr.New(400, "MEDIA_INVALID")
	}

	staged, ok := h.staging.take(stagingKey{caller.ID, fileID})
	if !ok {
		return nil, tgerr.New(400, "FILE_REFERENCE_EMPTY")
	}

	data := staged.assemble()
	sum := sha256.Sum256(data)

	key := hex.EncodeToString(sum[:])
	if err := h.store.Put(ctx, key, bytes.NewReader(data), int64(len(data)), teled.PutOptions{}); err != nil {
		return nil, h.internal(ctx, "store put", err)
	}

	file, err := h.db.SaveFile(ctx, teled.File{
		OwnerUserID: caller.ID, ObjectKey: key, Size: int64(len(data)), SHA256: sum[:], Kind: "photo",
	})
	if err != nil {
		return nil, h.internal(ctx, "save file", err)
	}

	entities, err := encodeEntities(req.Entities)
	if err != nil {
		return nil, tgerr.New(400, "ENTITY_BOUNDS_INVALID")
	}

	markup, err := botMarkup(caller, req.ReplyMarkup)
	if err != nil {
		return nil, err
	}

	if peer.isChannel {
		return h.sendChannel(ctx, caller, teled.ChannelOutgoing{
			ChannelID: peer.channel.ID, FromID: caller.ID, Text: req.Message, Entities: entities,
			RandomID: req.RandomID, MediaFileID: file.ID, ReplyToID: replyToID(req.ReplyTo), ReplyMarkup: markup,
			TopicID: replyTop(req.ReplyTo),
		})
	}

	sent, err := h.db.SendMessage(ctx, teled.Outgoing{
		FromID:         caller.ID,
		PeerID:         peer.key,
		Text:           req.Message,
		Entities:       entities,
		RandomID:       req.RandomID,
		MediaFileID:    file.ID,
		ReplyToLocalID: replyToID(req.ReplyTo),
		ReplyMarkup:    markup,
	})
	if err != nil {
		return nil, h.internal(ctx, "send media message", err)
	}

	h.deliver(ctx, sent)

	return h.sentUpdates(ctx, caller.ID, sent, req.RandomID)
}

// uploadGetFile serves a ranged read of stored media.
func (h *Handler) uploadGetFile(ctx context.Context, req *tg.UploadGetFileRequest) (tg.UploadFileClass, error) {
	if _, err := h.requireCaller(ctx); err != nil {
		return nil, err
	}

	if err := h.requireStore(); err != nil {
		return nil, err
	}

	id, accessHash, ok := locationID(req.Location)
	if !ok {
		return nil, tgerr.New(400, "LOCATION_INVALID")
	}

	file, ok, err := h.db.FileByID(ctx, id)
	if err != nil {
		return nil, h.internal(ctx, "file lookup", err)
	}

	if !ok || file.AccessHash != accessHash {
		return nil, tgerr.New(400, "FILE_ID_INVALID")
	}

	rc, err := h.store.GetRange(ctx, file.ObjectKey, req.Offset, int64(req.Limit))
	if err != nil {
		return nil, h.internal(ctx, "get range", err)
	}

	defer func() { _ = rc.Close() }()

	data, err := io.ReadAll(rc)
	if err != nil {
		return nil, h.internal(ctx, "read", err)
	}

	return &tg.UploadFile{Type: &tg.StorageFilePartial{}, Bytes: data}, nil
}

// photoMedia builds a MessageMediaPhoto for stored media.
func photoMedia(f teled.File) *tg.MessageMediaPhoto {
	photo := &tg.Photo{
		ID:            f.ID,
		AccessHash:    f.AccessHash,
		FileReference: f.FileReference,
		Date:          int(f.CreatedAt.Unix()),
		DCID:          1, // single-DC v1.
		Sizes:         []tg.PhotoSizeClass{&tg.PhotoSize{Type: "x", W: 1, H: 1, Size: int(f.Size)}},
	}
	photo.SetFlags()

	m := &tg.MessageMediaPhoto{}
	m.SetPhoto(photo)
	m.SetFlags()

	return m
}

func uploadedFileID(media tg.InputMediaClass) (int64, bool) {
	switch m := media.(type) {
	case *tg.InputMediaUploadedPhoto:
		return inputFileID(m.File)
	case *tg.InputMediaUploadedDocument:
		return inputFileID(m.File)
	default:
		return 0, false
	}
}

func inputFileID(f tg.InputFileClass) (int64, bool) {
	switch v := f.(type) {
	case *tg.InputFile:
		return v.ID, true
	case *tg.InputFileBig:
		return v.ID, true
	default:
		return 0, false
	}
}

func locationID(loc tg.InputFileLocationClass) (id, accessHash int64, ok bool) {
	switch v := loc.(type) {
	case *tg.InputPhotoFileLocation:
		return v.ID, v.AccessHash, true
	case *tg.InputDocumentFileLocation:
		return v.ID, v.AccessHash, true
	default:
		return 0, 0, false
	}
}
