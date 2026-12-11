// Package pull consumes market documents from a Pub/Sub pull subscription and
// decides, per message, whether to acknowledge or redeliver it.
package pull

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

// quarantineTimeout bounds how long parking a failed payload may take.
const quarantineTimeout = 30 * time.Second

// Ingester stores the readings in one message.
type Ingester interface {
	Ingest(ctx context.Context, msg consumption.Message) (int, error)
}

// Quarantiner parks a payload that failed permanently.
type Quarantiner interface {
	Quarantine(ctx context.Context, messageID string, payload []byte, reason string) error
}

// Decision says what to tell Pub/Sub about a handled message.
type Decision int

const (
	// Ack stops redelivery: the message was stored or parked.
	Ack Decision = iota
	// Nack asks for redelivery: the failure may clear on retry.
	Nack
)

// Handler turns an ingest outcome into an ack or nack.
type Handler struct {
	svc        Ingester
	quarantine Quarantiner
	log        *slog.Logger
}

// NewHandler builds a Handler. A nil log falls back to slog.Default().
func NewHandler(svc Ingester, q Quarantiner, log *slog.Logger) *Handler {
	if log == nil {
		log = slog.Default()
	}

	return &Handler{svc: svc, quarantine: q, log: log}
}

// Handle ingests msg and returns the delivery decision.
//
// Transient failures and cancellation are nacked so Pub/Sub redelivers.
// Anything else is permanent: the payload is quarantined and acked, because
// retrying it can only fail again. A failed quarantine is logged and still
// acked, for the same reason.
func (h *Handler) Handle(ctx context.Context, msg consumption.Message) Decision {
	started := time.Now()

	readings, err := h.svc.Ingest(ctx, msg)
	if err == nil {
		h.log.InfoContext(ctx, "message ingested",
			slog.String("message_id", msg.ID),
			slog.Int("bytes", len(msg.Payload)),
			slog.Int("readings", readings),
			slog.Int64("duration_ms", time.Since(started).Milliseconds()),
			slog.String("outcome", "stored"))

		return Ack
	}

	if isRetryable(ctx, err) {
		h.log.ErrorContext(ctx, "ingest failed, will be retried",
			slog.String("message_id", msg.ID),
			slog.String("error", err.Error()),
			slog.String("outcome", "retry"))

		return Nack
	}

	h.park(ctx, msg, err.Error())

	return Ack
}

func isRetryable(ctx context.Context, err error) bool {
	return errors.Is(err, consumption.ErrTransient) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded) ||
		ctx.Err() != nil
}

// park quarantines the payload on a context that outlives the receive context.
func (h *Handler) park(ctx context.Context, msg consumption.Message, reason string) {
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), quarantineTimeout)
	defer cancel()

	attrs := []any{
		slog.String("message_id", msg.ID),
		slog.String("reason", reason),
		slog.String("outcome", "quarantined"),
	}

	if err := h.quarantine.Quarantine(qctx, msg.ID, msg.Payload, reason); err != nil {
		h.log.ErrorContext(ctx, "quarantine failed", append(attrs, slog.String("error", err.Error()))...)

		return
	}

	h.log.ErrorContext(ctx, "payload quarantined", attrs...)
}
