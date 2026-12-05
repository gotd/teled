package mtproto

import (
	"context"
	"encoding/binary"

	"github.com/go-faster/errors"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/multierr"

	"github.com/gotd/log"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/crypto"
	"github.com/gotd/td/mt"
	"github.com/gotd/td/proto"
	"github.com/gotd/td/tgerr"
	"github.com/gotd/td/transport"
)

// rpcHandle decrypts an incoming encrypted message and dispatches it. It opens
// the root span for the request: there is no inbound trace context in the
// MTProto protocol, so each encrypted message starts a new trace.
func (s *Server) rpcHandle(ctx context.Context, c transport.Conn, b *bin.Buffer) (rerr error) {
	ctx, span := s.obs.tracer.Start(ctx, "mtproto.handle", trace.WithSpanKind(trace.SpanKindServer))

	defer func() {
		if rerr != nil {
			span.RecordError(rerr)
			span.SetStatus(codes.Error, rerr.Error())
		}

		span.End()
	}()

	s.obs.messages.Add(ctx, 1)

	m := &crypto.EncryptedMessage{}
	if err := m.DecodeWithoutCopy(b); err != nil {
		return errors.Wrap(err, "decode encrypted message")
	}

	key, ok, err := s.registry.getSession(ctx, m.AuthKeyID)
	if err != nil {
		return errors.Wrap(err, "lookup session")
	}

	if !ok {
		return errors.New("invalid session")
	}

	msg, err := s.cipher.Decrypt(key, m)
	if err != nil {
		return errors.Wrap(err, "decrypt message")
	}

	session := Session{
		ID:      msg.SessionID,
		AuthKey: key,
	}
	if conn := s.registry.createConnection(msg.SessionID, c); !conn.sentCreated() {
		log.For(s.log).Debug(ctx, "Send new_session_created", session.logAttr())
		// Salt is a deterministic bit reinterpretation of the key id bytes;
		// wraparound is intended, not an overflow bug.
		salt := int64(binary.LittleEndian.Uint64(key.ID[:])) // #nosec G115
		if err := s.sendSessionCreated(ctx, session, msg.MessageID, salt); err != nil {
			return err
		}
	}

	// Buffer now contains the plaintext message payload.
	b.ResetTo(msg.Data())

	if err := s.handle(&Request{
		DC:         s.dcID,
		Session:    session,
		MsgID:      msg.MessageID,
		Buf:        b,
		RequestCtx: ctx,
	}); err != nil {
		return errors.Wrap(err, "handle")
	}

	return nil
}

// handle processes a single decrypted message, unwrapping MTProto service
// messages and dispatching RPC bodies to the handler.
func (s *Server) handle(req *Request) error {
	in := req.Buf

	id, err := in.PeekID()
	if err != nil {
		return errors.Wrap(err, "peek id")
	}

	log.For(s.log).Debug(req.RequestCtx, "Got request",
		req.Session.logAttr(),
		log.Int64("msg_id", req.MsgID),
		log.String("type", s.types.Get(id)),
	)

	switch id {
	case mt.PingDelayDisconnectRequestTypeID:
		var pingReq mt.PingDelayDisconnectRequest
		if err := pingReq.Decode(in); err != nil {
			return err
		}

		return s.SendPong(req, pingReq.PingID)

	case mt.PingRequestTypeID:
		var pingReq mt.PingRequest
		if err := pingReq.Decode(in); err != nil {
			return err
		}

		return s.SendPong(req, pingReq.PingID)

	case mt.GetFutureSaltsRequestTypeID:
		var saltsReq mt.GetFutureSaltsRequest
		if err := saltsReq.Decode(in); err != nil {
			return err
		}

		return s.SendEternalSalt(req)

	case mt.RPCDropAnswerRequestTypeID:
		var drop mt.RPCDropAnswerRequest
		if err := drop.Decode(in); err != nil {
			return err
		}

		return s.SendResult(req, &mt.RPCAnswerDroppedRunning{})

	case proto.GZIPTypeID:
		var content proto.GZIP
		if err := content.Decode(in); err != nil {
			return errors.Wrap(err, "gzip")
		}

		req.Buf = &bin.Buffer{Buf: content.Data}

	case proto.MessageContainerTypeID:
		var container proto.MessageContainer
		if err := container.Decode(in); err != nil {
			return errors.Wrap(err, "container")
		}

		var err error
		for _, msg := range container.Messages {
			err = multierr.Append(err, s.handle(&Request{
				DC:         req.DC,
				Session:    req.Session,
				MsgID:      msg.ID,
				Buf:        &bin.Buffer{Buf: msg.Body},
				RequestCtx: req.RequestCtx,
			}))
		}

		return err
	}

	if !s.registry.firstSeen(req.Session.ID, req.MsgID) {
		// Sent again before its answer: it runs once, and the answer to
		// the first copy is on its way.
		log.For(s.log).Debug(req.RequestCtx, "Duplicate request", log.Int64("msg_id", req.MsgID))
		return nil
	}

	if err := s.handler.OnMessage(s, req); err != nil {
		var rpcErr *tgerr.Error
		if errors.As(err, &rpcErr) {
			return s.SendErr(req, rpcErr)
		}

		return err
	}

	return nil
}
