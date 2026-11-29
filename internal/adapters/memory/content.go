package memory

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

// ContentProvider is the provider name in the references of the memory content
// store.
const ContentProvider = "memory"

const contentPrefix = "mem/"

// Content is an in-memory content store. It implements inboundcontent.Fetcher.
// Unit tests use it.
type Content struct {
	mu       sync.Mutex
	objects  map[string][]byte
	requests int
	served   int64
	stopped  bool
	seq      int
}

var _ inboundcontent.Fetcher = (*Content)(nil)

// NewContent makes an empty store.
func NewContent() *Content { return &Content{objects: map[string][]byte{}} }

// Put stores a message and returns its reference.
func (c *Content) Put(data []byte) domain.ContentRef {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	loc := contentPrefix + strconv.Itoa(c.seq)
	c.objects[loc] = append([]byte(nil), data...)
	return domain.ContentRef{Provider: ContentProvider, Location: loc}
}

// Missing returns a permitted reference with no message.
func (c *Content) Missing() domain.ContentRef {
	return domain.ContentRef{Provider: ContentProvider, Location: contentPrefix + "missing"}
}

// Foreign returns the references that Fetch refuses.
func (c *Content) Foreign() []domain.ContentRef {
	return []domain.ContentRef{
		{Provider: "other", Location: contentPrefix + "1"},
		{Provider: ContentProvider, Location: "elsewhere/1"},
	}
}

// Requests returns the number of reads that reached the store.
func (c *Content) Requests() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.requests
}

// Served returns the number of bytes that the store sent.
func (c *Content) Served() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.served
}

// SetStopped makes the store not available.
func (c *Content) SetStopped(v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stopped = v
}

// Fetch reads a message.
func (c *Content) Fetch(ctx context.Context, ref domain.ContentRef, maxBytes int64) ([]byte, error) {
	if ref.Provider != ContentProvider || !strings.HasPrefix(ref.Location, contentPrefix) {
		return nil, inboundcontent.Refused("location_not_permitted")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.requests++
	if c.stopped {
		return nil, inboundcontent.Unavailable("store_stopped")
	}
	data, ok := c.objects[ref.Location]
	if !ok {
		return nil, inboundcontent.NotFound("no_object")
	}
	n := int64(len(data))
	if n > maxBytes+1 {
		n = maxBytes + 1
	}
	c.served += n
	if int64(len(data)) > maxBytes {
		return nil, inboundcontent.TooLarge("object_too_large")
	}
	return append([]byte(nil), data...), nil
}
