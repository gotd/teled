package mtproto

import (
	"context"

	"github.com/go-faster/errors"
	"go.opentelemetry.io/otel/trace"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgtrace"
)

// UnpackInvoke is a Handler middleware that unpacks Invoke*-like wrappers:
//
//	tg.InvokeWithLayerRequest
//	tg.InitConnectionRequest
//	tg.InvokeWithoutUpdatesRequest
//	tg.InvokeAfterMsgRequest
//	tg.InvokeAfterMsgsRequest
//	tgtrace.InvokeWithTraceRequest
//
// so the inner query reaches the next handler. The trace context of
// invokeWithTrace becomes the parent of the request's context: the
// handler's spans continue the client's trace, linked to the span of the
// message (see MessageSpan).
func UnpackInvoke(next Handler) Handler {
	return HandlerFunc(func(srv *Server, req *Request) error {
		id, err := req.Buf.PeekID()
		if err != nil {
			return err
		}

		var (
			obj peekIDObject
			r   bin.Decoder
		)

		for {
			switch id {
			case tg.InvokeWithLayerRequestTypeID:
				r = &tg.InvokeWithLayerRequest{Query: &obj}
			case tg.InitConnectionRequestTypeID:
				r = &tg.InitConnectionRequest{Query: &obj}
			case tg.InvokeWithoutUpdatesRequestTypeID:
				r = &tg.InvokeWithoutUpdatesRequest{Query: &obj}
			// A connection's messages are handled one at a time, in order, so
			// the messages these depend on are already done: just unwrap.
			case tg.InvokeAfterMsgRequestTypeID:
				r = &tg.InvokeAfterMsgRequest{Query: &obj}
			case tg.InvokeAfterMsgsRequestTypeID:
				r = &tg.InvokeAfterMsgsRequest{Query: &obj}
			case tgtrace.InvokeWithTraceRequestTypeID:
				r = &tgtrace.InvokeWithTraceRequest{Query: &obj}
			default:
				return next.OnMessage(srv, req)
			}

			if err := r.Decode(req.Buf); err != nil {
				return err
			}

			if tr, ok := r.(*tgtrace.InvokeWithTraceRequest); ok {
				ctx := withMessageSpan(req.RequestCtx)
				req.RequestCtx = tgtrace.Extract(ctx, nil, tr)
			}

			id = obj.TypeID
		}
	})
}

// peekIDObject is a bin.Decoder that captures the type ID of the wrapped query
// without consuming it.
type peekIDObject struct {
	TypeID uint32
}

func (t *peekIDObject) Decode(b *bin.Buffer) error {
	id, err := b.PeekID()
	if err != nil {
		return errors.Wrap(err, "peek id")
	}

	t.TypeID = id

	return nil
}

func (t *peekIDObject) Encode(*bin.Buffer) error {
	return errors.New("peekIDObject must not be encoded")
}

type messageSpanKey struct{}

// withMessageSpan keeps the span of the message in ctx before the client's
// trace context replaces it.
func withMessageSpan(ctx context.Context) context.Context {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return ctx
	}

	return context.WithValue(ctx, messageSpanKey{}, sc)
}

// MessageSpan returns the span of the MTProto message of a request whose
// trace came from the client, to link the request's span to it.
func MessageSpan(ctx context.Context) (trace.SpanContext, bool) {
	sc, ok := ctx.Value(messageSpanKey{}).(trace.SpanContext)

	return sc, ok
}
