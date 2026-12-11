package pull

import (
	"context"
	"errors"
	"fmt"

	"cloud.google.com/go/pubsub/v2"

	"github.com/pytsekas/experiment-go/internal/consumption"
)

// Run receives messages from sub and dispatches each to h until ctx is
// cancelled, returning nil on cancellation. markReady is called once, just
// before the blocking receive starts. The caller sets MaxOutstandingMessages
// on sub; Run pins NumGoroutines to one stream.
func Run(ctx context.Context, sub *pubsub.Subscriber, h *Handler, markReady func()) error {
	sub.ReceiveSettings.NumGoroutines = 1

	markReady()

	err := sub.Receive(ctx, func(msgCtx context.Context, m *pubsub.Message) {
		decision := h.Handle(msgCtx, consumption.Message{
			ID:         m.ID,
			Payload:    m.Data,
			Attributes: m.Attributes,
		})

		if decision == Ack {
			m.Ack()

			return
		}

		m.Nack()
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return fmt.Errorf("pubsub receive: %w", err)
	}

	return nil
}
