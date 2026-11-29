package inbound_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	appinbound "github.com/techorionai/constellation-email/internal/app/inbound"
	"github.com/techorionai/constellation-email/internal/domain"
	portinbound "github.com/techorionai/constellation-email/internal/ports/inbound"
	"github.com/techorionai/constellation-email/internal/ports/inboundcontent"
)

const rawMessage = "From: a@example.test\r\nSubject: hello\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nbody\r\n--b\r\nContent-Type: application/pdf\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\n\r\nPDF\r\n--b--\r\n"

type fixture struct {
	store   *memory.Inbound
	content *memory.Content
	events  *platformmock.OutboxWriter
	now     time.Time
	p       *appinbound.Processor
}

type options struct {
	fetcher  inboundcontent.Fetcher
	noFetch  bool
	maxBytes int64
	// maxAttempts is the limit of the attempts. 0 means 10.
	maxAttempts int
	// store wraps the store of the processor.
	store func(*memory.Inbound) portinbound.Store
	// log gets the log of the processor.
	log io.Writer
}

func newFixture(t *testing.T, o options) *fixture {
	t.Helper()
	f := &fixture{
		store: memory.NewInbound(), content: memory.NewContent(), events: &platformmock.OutboxWriter{},
		now: time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC),
	}
	var fetch inboundcontent.Fetcher = f.content
	if o.fetcher != nil {
		fetch = o.fetcher
	}
	if o.noFetch {
		fetch = nil
	}
	var st portinbound.Store = f.store
	if o.store != nil {
		st = o.store(f.store)
	}
	if o.maxAttempts == 0 {
		o.maxAttempts = 10
	}
	logOut := io.Discard
	if o.log != nil {
		logOut = o.log
	}
	p, err := appinbound.New(appinbound.Deps{
		Store: st, Content: fetch, Tx: &platformmock.Transactor{}, Events: f.events, ClientID: "email",
		MaxAttempts: o.maxAttempts, MaxAge: 24 * time.Hour, MaxBytes: o.maxBytes,
		Log: slog.New(slog.NewTextHandler(logOut, nil)), Now: func() time.Time { return f.now },
		Rand: func() float64 { return 0.5 },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.p = p
	return f
}

var seq int

func (f *fixture) add(t *testing.T, content domain.InboundContent, verdicts domain.Verdicts) string {
	t.Helper()
	seq++
	id := fmt.Sprintf("00000000-0000-7000-8000-%012d", seq)
	ok, err := f.store.Insert(context.Background(), portinbound.New{
		ID: id, Now: f.now, Receipt: domain.InboundReceipt{
			NotificationID: "n", ProviderRef: domain.ProviderRef{Provider: "test", ID: id}, ReceivedAt: f.now,
			Recipients: []domain.Address{"a@example.test", "b@example.test"}, Verdicts: verdicts, Content: content,
		},
	})
	if err != nil || !ok {
		t.Fatalf("insert: %v %v", ok, err)
	}
	return id
}

func (f *fixture) run(t *testing.T) {
	t.Helper()
	did, err := f.p.ProcessOne(context.Background())
	if err != nil || !did {
		t.Fatalf("ProcessOne: %v %v", did, err)
	}
}

func (f *fixture) state(id string) memory.InboundRow {
	r, _ := f.store.Row(id)
	return r
}

var pass = domain.Verdicts{Spam: domain.VerdictPass, Virus: domain.VerdictPass, SPF: domain.VerdictPass, DKIM: domain.VerdictPass, DMARC: domain.VerdictPass}

// U12: the processor.
func TestU12_Processor(t *testing.T) {
	ctx := context.Background()

	t.Run("inline_content", func(t *testing.T) {
		f := newFixture(t, options{})
		id := f.add(t, domain.InboundContent{Raw: []byte(rawMessage)}, pass)
		f.run(t)
		if r := f.state(id); r.State != domain.InboundAvailable {
			t.Fatalf("state = %+v", r)
		}
		evs := f.events.Events()
		if len(evs) != 1 || evs[0].Type != "email.inbound.received" || evs[0].Subject != "inbound-messages/"+id {
			t.Fatalf("events = %+v", evs)
		}
		data := evs[0].Data.(map[string]any)
		if data["attachmentCount"] != 1 || data["recipientCount"] != 2 || data["hasText"] != true || data["hasHtml"] != false || data["sizeBytes"] != int64(len(rawMessage)) {
			t.Errorf("data = %+v", data)
		}
		if text := fmt.Sprintf("%+v", data); strings.Contains(text, "hello") || strings.Contains(text, "example.test") {
			t.Errorf("the event data has the subject or an address: %s", text)
		}
		m, err := f.store.Get(ctx, id)
		if err != nil || m.Parsed.Subject != "hello" || len(m.Parsed.Attachments) != 1 {
			t.Errorf("message = %+v, %v", m, err)
		}
	})

	t.Run("stored_content", func(t *testing.T) {
		f := newFixture(t, options{})
		ref := f.content.Put([]byte(rawMessage))
		id := f.add(t, domain.InboundContent{Ref: &ref}, pass)
		f.run(t)
		if r := f.state(id); r.State != domain.InboundAvailable || len(f.events.Events()) != 1 {
			t.Fatalf("state = %+v, events = %d", r, len(f.events.Events()))
		}
	})

	t.Run("unavailable_10_times", func(t *testing.T) {
		f := newFixture(t, options{})
		f.content.SetStopped(true)
		ref := f.content.Put([]byte(rawMessage))
		id := f.add(t, domain.InboundContent{Ref: &ref}, pass)
		for i := 1; i <= 10; i++ {
			f.run(t)
			r := f.state(id)
			if i < 10 && r.State != domain.InboundPending {
				t.Fatalf("attempt %d: state = %q, want pending", i, r.State)
			}
			f.now = f.now.Add(time.Hour)
		}
		if r := f.state(id); r.State != domain.InboundFailed || r.FailureCode != domain.InboundFetchFailed || r.Attempts != 10 {
			t.Fatalf("row = %+v", r)
		}
		if len(f.events.Events()) != 0 {
			t.Errorf("events = %d, want 0", len(f.events.Events()))
		}
	})

	t.Run("unavailable_then_available", func(t *testing.T) {
		f := newFixture(t, options{})
		f.content.SetStopped(true)
		ref := f.content.Put([]byte(rawMessage))
		id := f.add(t, domain.InboundContent{Ref: &ref}, pass)
		f.run(t)
		f.content.SetStopped(false)
		f.now = f.now.Add(time.Hour)
		f.run(t)
		if r := f.state(id); r.State != domain.InboundAvailable || r.Attempts != 2 || len(f.events.Events()) != 1 {
			t.Fatalf("row = %+v, events = %d", r, len(f.events.Events()))
		}
	})

	t.Run("failure_codes", func(t *testing.T) {
		missing := func(f *fixture) domain.InboundContent {
			r := f.content.Missing()
			return domain.InboundContent{Ref: &r}
		}
		for name, tc := range map[string]struct {
			setup func(*fixture) domain.InboundContent
			opts  options
			want  string
		}{
			"not_found": {missing, options{}, domain.InboundContentNotFound},
			"too_large": {func(f *fixture) domain.InboundContent {
				r := f.content.Put([]byte(strings.Repeat("x", 100)))
				return domain.InboundContent{Ref: &r}
			}, options{maxBytes: 50}, domain.InboundTooLarge},
			"inline_too_large": {func(*fixture) domain.InboundContent {
				return domain.InboundContent{Raw: []byte(strings.Repeat("x", 100))}
			}, options{maxBytes: 50}, domain.InboundTooLarge},
			"unreadable": {func(*fixture) domain.InboundContent {
				return domain.InboundContent{Raw: []byte("this is not a header\r\n\r\nbody")}
			}, options{}, domain.InboundUnreadable},
			"nil_fetcher": {missing, options{noFetch: true}, domain.InboundContentRefused},
			"refused": {func(f *fixture) domain.InboundContent {
				r := f.content.Foreign()[0]
				return domain.InboundContent{Ref: &r}
			}, options{}, domain.InboundContentRefused},
		} {
			t.Run(name, func(t *testing.T) {
				f := newFixture(t, tc.opts)
				id := f.add(t, tc.setup(f), pass)
				f.run(t)
				r := f.state(id)
				if r.State != domain.InboundFailed || r.FailureCode != tc.want || r.HasRaw {
					t.Fatalf("row = %+v, want failed with %s", r, tc.want)
				}
				if len(f.events.Events()) != 0 {
					t.Errorf("events = %d", len(f.events.Events()))
				}
				if _, err := f.store.Get(ctx, id); !errors.Is(err, portinbound.ErrNotFound) {
					t.Errorf("get: %v", err)
				}
			})
		}
	})

	t.Run("virus_with_inline_content", func(t *testing.T) {
		f := newFixture(t, options{})
		v := pass
		v.Virus = domain.VerdictFail
		id := f.add(t, domain.InboundContent{Raw: []byte(rawMessage)}, v)
		f.run(t)
		if r := f.state(id); r.State != domain.InboundFailed || r.FailureCode != domain.InboundVirusDetected || r.HasRaw {
			t.Fatalf("row = %+v", r)
		}
		if len(f.events.Events()) != 0 {
			t.Errorf("events = %d", len(f.events.Events()))
		}
	})

	t.Run("other_virus_verdicts_make_an_event", func(t *testing.T) {
		for _, vv := range []domain.Verdict{domain.VerdictGray, domain.VerdictNone, domain.VerdictUnavailable} {
			f := newFixture(t, options{})
			v := pass
			v.Virus = vv
			id := f.add(t, domain.InboundContent{Raw: []byte(rawMessage)}, v)
			f.run(t)
			if r := f.state(id); r.State != domain.InboundAvailable || len(f.events.Events()) != 1 {
				t.Errorf("%s: row = %+v, events = %d", vv, r, len(f.events.Events()))
			}
		}
	})

	t.Run("store_error_after_parse", func(t *testing.T) {
		f := newFixture(t, options{})
		id := f.add(t, domain.InboundContent{Raw: []byte(rawMessage)}, pass)
		f.store.FailNext(errors.New("database down"))
		f.run(t)
		if r := f.state(id); r.State != domain.InboundPending {
			t.Fatalf("state = %q, want pending", r.State)
		}
		if len(f.events.Events()) != 0 {
			t.Errorf("events = %d, want 0", len(f.events.Events()))
		}
	})

	// R12: a store error is not a fault of the content. It does not set the state
	// failed with fetch_failed, also at the limit of the attempts.
	t.Run("store_error_at_the_attempt_limit_keeps_the_row_pending", func(t *testing.T) {
		f := newFixture(t, options{maxAttempts: 1})
		id := f.add(t, domain.InboundContent{Raw: []byte(rawMessage)}, pass)
		f.store.FailNext(errors.New("database down"))
		f.run(t)
		if r := f.state(id); r.State != domain.InboundPending || r.FailureCode != "" {
			t.Fatalf("row = %+v, want pending with no failure code", r)
		}
	})

	// R12: the processor logs a retry only if the store moved the next attempt.
	t.Run("no_retry_log_if_the_defer_fails", func(t *testing.T) {
		var logs strings.Builder
		f := newFixture(t, options{log: &logs, store: func(m *memory.Inbound) portinbound.Store { return deferFails{m} }})
		f.content.SetStopped(true)
		ref := f.content.Put([]byte(rawMessage))
		f.add(t, domain.InboundContent{Ref: &ref}, pass)
		f.run(t)
		if strings.Contains(logs.String(), "waits for a new attempt") {
			t.Errorf("the log has a retry entry although the store did not move the attempt: %s", logs.String())
		}
		if !strings.Contains(logs.String(), "cannot move the next attempt") {
			t.Errorf("the log has no error entry: %s", logs.String())
		}
	})

	t.Run("row_stored_by_another_instance_during_the_read", func(t *testing.T) {
		raced := &raceFetcher{}
		f := newFixture(t, options{fetcher: raced})
		raced.f = f
		ref := f.content.Put([]byte(rawMessage))
		id := f.add(t, domain.InboundContent{Ref: &ref}, pass)
		f.run(t)
		if r := f.state(id); r.State != domain.InboundAvailable || r.Attempts != 2 {
			t.Fatalf("row = %+v, want the result of the other instance", r)
		}
		if n := len(f.events.Events()); n != 0 {
			t.Errorf("events = %d, want 0 (this instance wrote no event)", n)
		}
	})
}

// deferFails is a store whose Defer fails.
type deferFails struct{ *memory.Inbound }

func (deferFails) Defer(context.Context, portinbound.Claim, time.Time) (bool, error) {
	return false, errors.New("database down")
}

// raceFetcher takes the row again with a later clock and stores a result, as a
// second instance does after the lease ends.
type raceFetcher struct {
	f *fixture
}

func (r *raceFetcher) Fetch(ctx context.Context, ref domain.ContentRef, limit int64) ([]byte, error) {
	other, err := r.f.store.Claim(ctx, r.f.now.Add(time.Hour), time.Minute, 10)
	if err != nil {
		return nil, err
	}
	if ok, err := r.f.store.Store(ctx, other, portinbound.Result{Raw: []byte(rawMessage)}, r.f.now); err != nil || !ok {
		if err == nil {
			err = errors.New("the store step changed no row")
		}
		return nil, fmt.Errorf("the other instance cannot store: %w", err)
	}
	return r.f.content.Fetch(ctx, ref, limit)
}
