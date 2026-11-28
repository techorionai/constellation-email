//go:build integration

package valkeyqueue_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/resources/test/containers"
	valkeygo "github.com/valkey-io/valkey-go"

	"github.com/techorionai/constellation-email/internal/adapters/valkeyqueue"
	"github.com/techorionai/constellation-email/internal/domain"
)

// deployRule is the command rule of the deploy repository for a service in
// VALKEY_SCRIPTING_SERVICES (techorionai/constellation-deploy#29, decision D9).
const deployRule = "~email:* +@all -@admin -@dangerous -@scripting -function +eval +evalsha"

func client(t *testing.T, address, user, password string) valkeygo.Client {
	t.Helper()
	c, err := valkeygo.NewClient(valkeygo.ClientOption{InitAddress: []string{address}, Username: user, Password: password, DisableCache: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func newQueue(t *testing.T, c valkeygo.Client) *valkeyqueue.Queue {
	t.Helper()
	q, err := valkeyqueue.New(c, "email:sendq")
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// I2: 2 workers lease at the same time and get different IDs. A lease that ends
// gives the ID back. Retry and Ack work. The due times are the given times.
func TestI2_QueueLease(t *testing.T) {
	ctx := context.Background()
	v := containers.Valkey(t)
	q := newQueue(t, v.Admin(t))
	now := time.Now().UTC().Truncate(time.Millisecond)
	const n = 40
	for i := range n {
		if err := q.Enqueue(ctx, domain.MessageID(fmt.Sprintf("id-%02d", i)), now.Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	// A message with a due time in the future is not leased.
	if err := q.Enqueue(ctx, "future", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// Enqueue does not change an ID that exists.
	if err := q.Enqueue(ctx, "id-00", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		got  [2][]domain.MessageID
		errs []error
	)
	for w := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				ids, err := q.Lease(ctx, now, 3, 2*time.Second)
				mu.Lock()
				if err != nil {
					errs = append(errs, err)
				}
				got[w] = append(got[w], ids...)
				mu.Unlock()
				if err != nil || len(ids) == 0 {
					return
				}
			}
		}()
	}
	wg.Wait()
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	all := append(append([]domain.MessageID{}, got[0]...), got[1]...)
	slices.Sort(all)
	if len(all) != n || len(slices.Compact(slices.Clone(all))) != n {
		t.Fatalf("the workers leased %d IDs (%d different), want %d different IDs", len(all), len(slices.Compact(slices.Clone(all))), n)
	}
	if len(got[0]) == 0 || len(got[1]) == 0 {
		t.Logf("one worker got all IDs: %d and %d", len(got[0]), len(got[1]))
	}
	// A leased ID is not due. After the lease, it is due again.
	if ids, err := q.Lease(ctx, now, 100, time.Second); err != nil || len(ids) != 0 {
		t.Fatalf("a second lease gave %v %v", ids, err)
	}
	later := now.Add(3 * time.Second)
	ids, err := q.Lease(ctx, later, 100, time.Second)
	if err != nil || len(ids) != n {
		t.Fatalf("after the lease ended: %d IDs %v, want %d", len(ids), err, n)
	}
	// Retry sets the due time. Ack removes the ID.
	due := later.Add(time.Minute)
	if err := q.Retry(ctx, "id-01", due); err != nil {
		t.Fatal(err)
	}
	admin := v.Admin(t)
	score, err := admin.Do(ctx, admin.B().Zscore().Key("email:sendq").Member("id-01").Build()).ToFloat64()
	if err != nil || int64(score) != due.UnixMilli() {
		t.Fatalf("the due time is %v (%v), want %d", score, err, due.UnixMilli())
	}
	if err := q.Ack(ctx, "id-01"); err != nil {
		t.Fatal(err)
	}
	if depth, err := q.Depth(ctx); err != nil || depth != n {
		t.Fatalf("depth = %d (%v), want %d (the %d IDs minus one, plus the future ID, plus the first ID)", depth, err, n, n-1)
	}
	// Retry does not add an ID that is not in the queue.
	if err := q.Retry(ctx, "id-01", due); err != nil {
		t.Fatal(err)
	}
	if depth, _ := q.Depth(ctx); depth != n {
		t.Fatalf("Retry added an ID: depth = %d", depth)
	}
}

// I22: the queue works with the Valkey user of the deploy repository. The lease
// script with a key of another prefix gives NOPERM. The script source has no key
// name that is not KEYS[n].
func TestI22_QueueWithTheDeployACL(t *testing.T) {
	ctx := context.Background()
	v := containers.Valkey(t)
	admin := v.Admin(t)
	args := append([]string{"ACL", "SETUSER", "email_user", "on", ">pw"}, strings.Fields(deployRule)...)
	if err := admin.Do(ctx, admin.B().Arbitrary(args[0]).Args(args[1:]...).Build()).Error(); err != nil {
		t.Fatal(err)
	}
	c := client(t, v.Address(), "email_user", "pw")
	q := newQueue(t, c)
	now := time.Now().UTC()
	if err := q.Enqueue(ctx, "m1", now.Add(-time.Second)); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}
	ids, err := q.Lease(ctx, now, 10, time.Minute)
	if err != nil || len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("Lease: %v %v", ids, err)
	}
	if err := q.Retry(ctx, "m1", now.Add(time.Minute)); err != nil {
		t.Fatalf("Retry: %v", err)
	}
	if depth, err := q.Depth(ctx); err != nil || depth != 1 {
		t.Fatalf("Depth: %d %v", depth, err)
	}
	if err := q.Ack(ctx, "m1"); err != nil {
		t.Fatalf("Ack: %v", err)
	}
	// The script with a key of another prefix.
	script := valkeygo.NewLuaScript(valkeyqueue.LeaseScript())
	err = script.Exec(ctx, c, []string{"other:sendq"}, []string{"0", "1", "1000"}).Error()
	if err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("the script with the key other:sendq: error = %v, want NOPERM", err)
	}
	// Other scripting commands stay refused.
	if err := c.Do(ctx, c.B().Arbitrary("SCRIPT").Args("FLUSH").Build()).Error(); err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("SCRIPT FLUSH: error = %v, want NOPERM", err)
	}
	// The source names no key but KEYS[n]: each redis.call has KEYS[n] as its
	// second argument, and the source has no key prefix.
	src := valkeyqueue.LeaseScript()
	calls := regexp.MustCompile(`redis\.call\('[A-Z]+',\s*([^,)]+)`).FindAllStringSubmatch(src, -1)
	if len(calls) == 0 {
		t.Fatal("the script has no call")
	}
	for _, m := range calls {
		if !regexp.MustCompile(`^KEYS\[\d+\]$`).MatchString(strings.TrimSpace(m[1])) {
			t.Errorf("a call has the key argument %q, want KEYS[n]", m[1])
		}
	}
	if strings.Contains(src, "email") || strings.Contains(src, "..") {
		t.Error("the script makes a key name from a text")
	}
}
