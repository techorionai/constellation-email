package queries_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/queries"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
	"github.com/techorionai/constellation-email/internal/ports/inbound"
)

// rawStore counts the reads of the raw bytes.
type rawStore struct {
	*memory.Inbound
	raws atomic.Int32
}

func (s *rawStore) Raw(ctx context.Context, id string) ([]byte, error) {
	s.raws.Add(1)
	return s.Inbound.Raw(ctx, id)
}

const (
	oneAttachment = "From: a@example.test\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\nPDF\r\n--b--\r\n"
	badBase64 = "From: a@example.test\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: application/pdf\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\nQUJD*GVm\r\n--b--\r\n"
)

func inboundSetup(t *testing.T, raw string) (*rawStore, *platformmock.AuditWriter, queries.InboundReader, string) {
	t.Helper()
	store := &rawStore{Inbound: memory.NewInbound()}
	id := "0198a1b2-0000-7000-8000-000000000001"
	ok, err := store.Insert(context.Background(), inbound.New{ID: id, Now: base, Receipt: domain.InboundReceipt{
		NotificationID: "n", ProviderRef: domain.ProviderRef{Provider: "test", ID: id}, ReceivedAt: base,
		Recipients: []domain.Address{"a@example.test"}, Content: domain.InboundContent{Raw: []byte(raw)},
	}})
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	c, err := store.Claim(context.Background(), base, time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := domain.ParseInbound([]byte(raw), domain.DefaultInboundLimits(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := store.Store(context.Background(), c, inbound.Result{Raw: []byte(raw), Message: msg}, base); err != nil || !ok {
		t.Fatalf("store: %v %v", ok, err)
	}
	aw := &platformmock.AuditWriter{}
	return store, aw, queries.InboundReader{Store: store, Tx: &platformmock.Transactor{}, Audit: aw}, id
}

func lastResult(t *testing.T, aw *platformmock.AuditWriter) string {
	t.Helper()
	es := aw.Entries()
	if len(es) == 0 {
		return ""
	}
	return es[len(es)-1].Details["result"].(string)
}

// R4: the audit entry of getAttachment comes after the parse. A missing
// attachment gives the result not_found. A parse error that is not a missing
// attachment gives an internal error and no entry.
func TestGetAttachmentAuditsAfterTheParse(t *testing.T) {
	ctx := context.Background()
	_, aw, reader, id := inboundSetup(t, oneAttachment)
	h, err := queries.NewGetInboundAttachment(reader, domain.DefaultInboundLimits(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := h.Execute(ctx, queries.GetInboundAttachment{ID: id, Index: 0})
	if err != nil || string(res.Data) != "PDF" {
		t.Fatalf("attachment 0: %+v, %v", res, err)
	}
	res.Release()
	if n := len(aw.Entries()); n != 1 || lastResult(t, aw) != "success" {
		t.Fatalf("entries = %d, result = %q, want 1 and success", n, lastResult(t, aw))
	}
	_, err = h.Execute(ctx, queries.GetInboundAttachment{ID: id, Index: 5})
	var pe *apperrors.ProblemError
	if !errors.As(err, &pe) || pe.Code != queries.CodeAttachmentNotFound {
		t.Fatalf("attachment 5: %v, want attachment_not_found", err)
	}
	if n := len(aw.Entries()); n != 2 || lastResult(t, aw) != "not_found" {
		t.Fatalf("entries = %d, result = %q, want 2 and not_found (no success entry for a missing attachment)", n, lastResult(t, aw))
	}

	// A body that is not valid base64: an internal error, not a 404, no entry.
	_, aw2, reader2, id2 := inboundSetup(t, badBase64)
	h2, err := queries.NewGetInboundAttachment(reader2, domain.DefaultInboundLimits(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = h2.Execute(ctx, queries.GetInboundAttachment{ID: id2, Index: 0})
	if err == nil || errors.As(err, &pe) || !errors.Is(err, domain.ErrAttachmentCorrupt) {
		t.Fatalf("corrupt attachment: %v, want an internal error with ErrAttachmentCorrupt", err)
	}
	if n := len(aw2.Entries()); n != 0 {
		t.Errorf("entries = %d, want 0 for an internal error", n)
	}
}

// R6: a request takes a slot before it reads the raw bytes. With no free slot, the
// read does not start.
func TestRawReadsWaitForASlot(t *testing.T) {
	store, _, _, id := inboundSetup(t, oneAttachment)
	// The semaphore is private, so hold it with a blocking store.
	blocking := &blockingStore{Inbound: store.Inbound, release: make(chan struct{}), entered: make(chan struct{}, 4)}
	br := queries.InboundReader{Store: blocking, Tx: &platformmock.Transactor{}, Audit: &platformmock.AuditWriter{}}
	rawH, err := queries.NewGetInboundRaw(br, 1)
	if err != nil {
		t.Fatal(err)
	}
	attH, err := queries.NewGetInboundAttachment(br, domain.DefaultInboundLimits(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, run := range map[string]func(ctx context.Context) error{
		"raw": func(ctx context.Context) error {
			res, err := rawH.Execute(ctx, queries.GetInboundRaw{ID: id})
			if err == nil {
				res.Release()
			}
			return err
		},
		"attachment": func(ctx context.Context) error {
			res, err := attH.Execute(ctx, queries.GetInboundAttachment{ID: id, Index: 0})
			if err == nil {
				res.Release()
			}
			return err
		},
	} {
		blocking.release = make(chan struct{})
		blocking.reads.Store(0)
		first := make(chan error, 1)
		go func() { first <- run(context.Background()) }()
		<-blocking.entered // the first request holds the slot and waits in the store
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := run(ctx)
		cancel()
		var pe *apperrors.ProblemError
		if !errors.As(err, &pe) || pe.Status != 503 {
			t.Errorf("%s: second request: %v, want a 503 error", name, err)
		}
		if n := blocking.reads.Load(); n != 1 {
			t.Errorf("%s: reads of the raw bytes = %d, want 1 (the second request has no slot)", name, n)
		}
		close(blocking.release)
		if err := <-first; err != nil {
			t.Errorf("%s: first request: %v", name, err)
		}
	}
}

type blockingStore struct {
	*memory.Inbound
	release chan struct{}
	entered chan struct{}
	reads   atomic.Int32
}

func (s *blockingStore) Raw(ctx context.Context, id string) ([]byte, error) {
	s.reads.Add(1)
	s.entered <- struct{}{}
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	return s.Inbound.Raw(ctx, id)
}

// R19: a successful read keeps the slot until the caller calls Release. An error
// frees the slot at once. More than one call of Release is safe.
func TestSlotIsHeldUntilRelease(t *testing.T) {
	_, _, reader, id := inboundSetup(t, oneAttachment)
	rawH, err := queries.NewGetInboundRaw(reader, 1)
	if err != nil {
		t.Fatal(err)
	}
	attH, err := queries.NewGetInboundAttachment(reader, domain.DefaultInboundLimits(), 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	busy := func(run func(ctx context.Context) error) bool {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		var pe *apperrors.ProblemError
		return errors.As(run(ctx), &pe) && pe.Status == 503
	}
	rawRun := func(ctx context.Context) error {
		res, err := rawH.Execute(ctx, queries.GetInboundRaw{ID: id})
		if err == nil {
			res.Release()
		}
		return err
	}
	attRun := func(ctx context.Context) error {
		res, err := attH.Execute(ctx, queries.GetInboundAttachment{ID: id, Index: 0})
		if err == nil {
			res.Release()
		}
		return err
	}

	rawRes, err := rawH.Execute(context.Background(), queries.GetInboundRaw{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !busy(rawRun) {
		t.Error("raw: the slot is free before Release, want it held")
	}
	rawRes.Release()
	rawRes.Release()
	if busy(rawRun) {
		t.Error("raw: the slot is held after Release, want it free")
	}

	attRes, err := attH.Execute(context.Background(), queries.GetInboundAttachment{ID: id, Index: 0})
	if err != nil {
		t.Fatal(err)
	}
	if !busy(attRun) {
		t.Error("attachment: the slot is free before Release, want it held")
	}
	attRes.Release()
	if busy(attRun) {
		t.Error("attachment: the slot is held after Release, want it free")
	}
	// An error frees the slot.
	if _, err := attH.Execute(context.Background(), queries.GetInboundAttachment{ID: id, Index: 5}); err == nil {
		t.Fatal("index 5: want an error")
	}
	if busy(attRun) {
		t.Error("attachment: the slot is held after an error, want it free")
	}
}
