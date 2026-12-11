package pull

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

type stubIngester struct {
	t  *testing.T
	fn func(ctx context.Context, msg consumption.Message) (int, error)
}

func (s stubIngester) Ingest(ctx context.Context, msg consumption.Message) (int, error) {
	if s.fn == nil {
		s.t.Fatalf("unexpected Ingest call")
	}

	return s.fn(ctx, msg)
}

type quarantineCall struct {
	id      string
	payload []byte
	reason  string
}

type stubQuarantiner struct {
	t     *testing.T
	fn    func() error
	calls *[]quarantineCall
}

func (s stubQuarantiner) Quarantine(_ context.Context, id string, payload []byte, reason string) error {
	if s.fn == nil {
		s.t.Fatalf("unexpected Quarantine call")
	}

	*s.calls = append(*s.calls, quarantineCall{id: id, payload: payload, reason: reason})

	return s.fn()
}

func TestHandle(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		payload    []byte
		ingestRes  int
		ingestErr  error
		cancelled  bool
		quarantine func() error
		want       Decision
		wantCall   bool
		wantReason string
	}{
		{name: "stored", payload: []byte("<x/>"), ingestRes: 12, want: Ack},
		{name: "transient", payload: []byte("<x/>"), ingestErr: fmt.Errorf("bq: %w", consumption.ErrTransient), want: Nack},
		{
			name: "permanent", payload: []byte("<x/>"), ingestErr: errors.New("no parser for root"),
			quarantine: func() error { return nil }, want: Ack, wantCall: true, wantReason: "no parser for root",
		},
		{
			name: "quarantine fails", payload: []byte("<x/>"), ingestErr: errors.New("bad"),
			quarantine: func() error { return errors.New("gcs down") }, want: Ack, wantCall: true, wantReason: "bad",
		},
		{name: "ctx cancelled", payload: []byte("<x/>"), ingestErr: context.Canceled, cancelled: true, want: Nack},
		{
			name: "cancelled ctx, opaque error", payload: []byte("<x/>"),
			ingestErr: errors.New("rpc error: code = Canceled"), cancelled: true, want: Nack,
		},
		{
			name: "deadline", payload: []byte("<x/>"),
			ingestErr: fmt.Errorf("parse: %w", context.DeadlineExceeded), want: Nack,
		},
		{
			name: "empty payload", ingestErr: errors.New("EOF"),
			quarantine: func() error { return nil }, want: Ack, wantCall: true, wantReason: "EOF",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var calls []quarantineCall

			ing := stubIngester{t: t, fn: func(context.Context, consumption.Message) (int, error) {
				return tc.ingestRes, tc.ingestErr
			}}
			q := stubQuarantiner{t: t, fn: tc.quarantine, calls: &calls}
			h := NewHandler(ing, q, slog.New(slog.NewTextHandler(io.Discard, nil)))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			if tc.cancelled {
				cancel()
			}

			got := h.Handle(ctx, consumption.Message{ID: "m-1", Payload: tc.payload})
			if got != tc.want {
				t.Fatalf("decision = %v, want %v", got, tc.want)
			}

			if !tc.wantCall {
				if len(calls) != 0 {
					t.Fatalf("quarantine called %d times, want 0", len(calls))
				}

				return
			}

			if len(calls) != 1 {
				t.Fatalf("quarantine called %d times, want 1", len(calls))
			}

			call := calls[0]
			if call.id != "m-1" || string(call.payload) != string(tc.payload) || (tc.payload == nil) != (call.payload == nil) {
				t.Errorf("quarantine call = %+v, want id m-1 payload %q", call, tc.payload)
			}

			if !strings.Contains(call.reason, tc.wantReason) {
				t.Errorf("reason %q does not contain %q", call.reason, tc.wantReason)
			}
		})
	}
}
