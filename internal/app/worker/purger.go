package worker

import (
	"context"
	"fmt"

	"github.com/techorionai/constellation-platform-go/retention"

	"github.com/techorionai/constellation-email/internal/ports/messages"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
)

// Purger is the retention purger of the messages (decision D21). It deletes the
// messages that are older than the period, with their recipients, and it removes
// the queue entry of each deleted message.
type Purger struct {
	Store messages.Store
	Queue sendqueue.Queue
}

var _ retention.Purger = Purger{}

// Purge deletes at most params.Limit messages with a send time before
// params.Before. It returns the number of deleted messages.
func (p Purger) Purge(ctx context.Context, params retention.PurgeParams) (int, error) {
	ids, err := p.Store.DeleteBefore(ctx, params.Before, params.Limit)
	if err != nil {
		return 0, fmt.Errorf("delete the old messages: %w", err)
	}
	for _, id := range ids {
		if err := p.Queue.Ack(ctx, id); err != nil {
			return len(ids), fmt.Errorf("remove a deleted message from the queue: %w", err)
		}
	}
	return len(ids), nil
}
