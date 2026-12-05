package teledtest_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgtrace"

	"github.com/gotd/teled/teledtest"
)

// A client's trace goes on in the server: the span of a request in teled
// is a child of the client's span, linked to the span of its message.
func TestTraceContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	spans := tracetest.NewSpanRecorder()
	srv := teledtest.NewWithOptions(t, teledtest.Options{
		Memory:         true,
		TracerProvider: sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)),
	})

	storage := &session.StorageMemory{}
	_, err := srv.SignUp(ctx, storage, "+15550002222", "Grace")
	require.NoError(t, err)

	opts := srv.ClientOptions(storage)
	tgtrace.Apply(&opts, nil)

	client := telegram.NewClient(telegram.TestAppID, telegram.TestAppHash, opts)
	tracer := sdktrace.NewTracerProvider().Tracer("client")

	var parent sdktrace.ReadOnlySpan

	require.NoError(t, client.Run(ctx, func(ctx context.Context) error {
		ctx, span := tracer.Start(ctx, "bot: handle update")
		defer span.End()

		_, err := client.API().MessagesGetDialogs(ctx, &tg.MessagesGetDialogsRequest{
			OffsetPeer: &tg.InputPeerEmpty{}, Limit: 1,
		})
		parent = span.(sdktrace.ReadOnlySpan)

		return err
	}))

	var found bool

	for _, s := range spans.Ended() {
		if s.Parent().SpanID() != parent.SpanContext().SpanID() {
			continue
		}

		found = true

		require.Equal(t, parent.SpanContext().TraceID(), s.SpanContext().TraceID())
		require.Contains(t, s.Name(), "messages.getDialogs")
		require.True(t, s.Parent().IsRemote())
		require.Len(t, s.Links(), 1, "to the span of the message")
	}

	require.True(t, found, "a server span under the client's span")
}
