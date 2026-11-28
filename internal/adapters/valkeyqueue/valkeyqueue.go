// Package valkeyqueue is the Valkey adapter of the send queue port. It keeps the
// message IDs in one sorted set. The score of an ID is its due time in
// milliseconds. PostgreSQL has the state of each message, so a lost key loses no
// message: the reconcile job puts the IDs back (decision D9).
package valkeyqueue

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	valkeygo "github.com/valkey-io/valkey-go"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/sendqueue"
)

// leaseScript gives the lease of the due IDs in one step, so that each instance
// gets different IDs. It uses KEYS[1] as the only key name. It does not make a
// key name from a text or from ARGV, so that Valkey checks the key rule of the
// ACL user before the script runs (decision D8). ARGV[1] is now in milliseconds,
// ARGV[2] is the largest number of IDs, and ARGV[3] is the lease time in
// milliseconds.
const leaseScript = `
local ids = redis.call('ZRANGEBYSCORE', KEYS[1], '-inf', ARGV[1], 'LIMIT', 0, tonumber(ARGV[2]))
local expires = string.format('%.0f', tonumber(ARGV[1]) + tonumber(ARGV[3]))
for _, id in ipairs(ids) do
  redis.call('ZADD', KEYS[1], 'XX', expires, id)
end
return ids
`

// LeaseScript returns the source of the lease script. A test uses it to check
// the key rule.
func LeaseScript() string { return leaseScript }

// Queue is the send queue.
type Queue struct {
	client valkeygo.Client
	key    string
	lease  *valkeygo.Lua
}

var _ sendqueue.Queue = (*Queue)(nil)

// New makes the queue. key is the key of the sorted set, made with the key
// prefix of the service, for example "email:sendq".
func New(client valkeygo.Client, key string) (*Queue, error) {
	if client == nil || key == "" {
		return nil, errors.New("valkeyqueue: the client and the key are required")
	}
	return &Queue{client: client, key: key, lease: valkeygo.NewLuaScript(leaseScript)}, nil
}

// Key returns the key of the sorted set.
func (q *Queue) Key() string { return q.key }

func score(t time.Time) string { return strconv.FormatInt(t.UnixMilli(), 10) }

// wrap marks an error of the connection as unavailable. An error reply of the
// server, for example NOPERM, is not marked.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := valkeygo.IsValkeyErr(err); ok {
		return fmt.Errorf("valkeyqueue: %s: %w", op, err)
	}
	return fmt.Errorf("valkeyqueue: %s: %w: %w", op, sendqueue.ErrUnavailable, err)
}

// Enqueue adds the ID if it is not in the queue (ZADD NX).
func (q *Queue) Enqueue(ctx context.Context, id domain.MessageID, due time.Time) error {
	cmd := q.client.B().Arbitrary("ZADD").Keys(q.key).Args("NX", score(due), string(id)).Build()
	return wrap("enqueue", q.client.Do(ctx, cmd).Error())
}

// Lease gives the lease of the IDs that are due.
func (q *Queue) Lease(ctx context.Context, now time.Time, max int, lease time.Duration) ([]domain.MessageID, error) {
	args := []string{score(now), strconv.Itoa(max), strconv.FormatInt(lease.Milliseconds(), 10)}
	ids, err := q.lease.Exec(ctx, q.client, []string{q.key}, args).AsStrSlice()
	if err != nil {
		return nil, wrap("lease", err)
	}
	out := make([]domain.MessageID, 0, len(ids))
	for _, id := range ids {
		out = append(out, domain.MessageID(id))
	}
	return out, nil
}

// Ack removes the ID.
func (q *Queue) Ack(ctx context.Context, id domain.MessageID) error {
	cmd := q.client.B().Arbitrary("ZREM").Keys(q.key).Args(string(id)).Build()
	return wrap("ack", q.client.Do(ctx, cmd).Error())
}

// Retry sets the due time of an ID that is in the queue (ZADD XX).
func (q *Queue) Retry(ctx context.Context, id domain.MessageID, due time.Time) error {
	cmd := q.client.B().Arbitrary("ZADD").Keys(q.key).Args("XX", score(due), string(id)).Build()
	return wrap("retry", q.client.Do(ctx, cmd).Error())
}

// Depth returns the number of IDs in the queue.
func (q *Queue) Depth(ctx context.Context) (int, error) {
	n, err := q.client.Do(ctx, q.client.B().Arbitrary("ZCARD").Keys(q.key).Build()).AsInt64()
	if err != nil {
		return 0, wrap("depth", err)
	}
	return int(n), nil
}
