// Package sendqueue is the port of the queue of the send path. The queue has the
// IDs of the messages and their due times. The store of the messages has the
// state.
package sendqueue

import (
	"context"
	"errors"
	"time"

	"github.com/techorionai/constellation-email/internal/domain"
)

// ErrUnavailable means that the queue did not answer.
var ErrUnavailable = errors.New("the queue is not available")

// Queue is a queue with a due time for each message.
type Queue interface {
	// Enqueue adds a message that is not in the queue. A message that is in the
	// queue does not change, also if it has a lease.
	Enqueue(ctx context.Context, id domain.MessageID, due time.Time) error
	// Lease returns at most max messages with a due time of now or before, and
	// gives each a lease until now plus lease. Each instance gets different
	// messages. A message returns to the queue when its lease ends.
	Lease(ctx context.Context, now time.Time, max int, lease time.Duration) ([]domain.MessageID, error)
	// Ack removes a message.
	Ack(ctx context.Context, id domain.MessageID) error
	// Retry sets the due time of a message that is in the queue.
	Retry(ctx context.Context, id domain.MessageID, due time.Time) error
	// Depth returns the number of messages in the queue.
	Depth(ctx context.Context) (int, error)
}
