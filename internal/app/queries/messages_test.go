package queries_test

import (
	"context"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"

	"github.com/techorionai/constellation-email/internal/adapters/memory"
	"github.com/techorionai/constellation-email/internal/app/queries"
	apperrors "github.com/techorionai/constellation-email/internal/common/errors"
	"github.com/techorionai/constellation-email/internal/domain"
)

var base = time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)

func seed(t *testing.T) *memory.Messages {
	t.Helper()
	s := memory.NewMessages()
	for i, app := range []string{"helpdesk", "helpdesk", "portal"} {
		at := base.Add(time.Duration(i) * time.Minute)
		state := domain.StateSent
		if i == 1 {
			state = domain.StateFailed
		}
		err := s.Insert(context.Background(), domain.Message{
			ID: domain.MessageID("0198a1b2-0000-7000-8000-00000000000" + string(rune('1'+i))), SenderApp: app, State: state,
			CreatedAt: at, UpdatedAt: at, SendAt: at,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return s
}

var (
	appRead  = auth.Principal{ID: "h", Type: auth.PrincipalService, App: "helpdesk", Scopes: []string{"email:message:read"}}
	noApp    = auth.Principal{ID: "u", Type: auth.PrincipalUser, Scopes: []string{"email:message:read"}}
	readAll  = auth.Principal{ID: "v", Type: auth.PrincipalService, App: "viewer", Scopes: []string{"email:message:read", "email:message:read_all"}}
	portalID = "0198a1b2-0000-7000-8000-000000000003"
)

func isNotFound(err error) bool {
	pe, ok := apperrors.AsProblem(err)
	return ok && pe.Status == 404 && pe.Code == "message_not_found"
}

// I13 (the rules, with the in-memory store): the read rule of decision D23.
func TestReadRule(t *testing.T) {
	ctx := context.Background()
	s := seed(t)
	get, list := queries.NewGetMessage(s), queries.NewListMessages(s)

	if _, err := get.Execute(ctx, queries.GetMessage{ID: portalID, Principal: appRead}); !isNotFound(err) {
		t.Errorf("a message of another app: error = %v", err)
	}
	if _, err := get.Execute(ctx, queries.GetMessage{ID: portalID, Principal: noApp}); !isNotFound(err) {
		t.Errorf("a principal with no app: error = %v", err)
	}
	if _, err := get.Execute(ctx, queries.GetMessage{ID: portalID, Principal: readAll}); err != nil {
		t.Errorf("read_all: error = %v", err)
	}
	if _, err := get.Execute(ctx, queries.GetMessage{ID: "0198a1b2-0000-7000-8000-0000000000ff", Principal: readAll}); !isNotFound(err) {
		t.Errorf("a message that does not exist: error = %v", err)
	}

	res, err := list.Execute(ctx, queries.ListMessages{Principal: noApp})
	if err != nil || len(res.Items) != 0 {
		t.Errorf("no app: %+v %v", res, err)
	}
	res, err = list.Execute(ctx, queries.ListMessages{Principal: appRead})
	if err != nil || len(res.Items) != 2 {
		t.Errorf("app: %+v %v", res, err)
	}
	res, err = list.Execute(ctx, queries.ListMessages{Principal: readAll})
	if err != nil || len(res.Items) != 3 || res.Items[0].ID != domain.MessageID(portalID) {
		t.Errorf("read_all: %+v %v", res, err)
	}
	// The filters.
	res, _ = list.Execute(ctx, queries.ListMessages{Principal: readAll, Status: "failed"})
	if len(res.Items) != 1 {
		t.Errorf("status filter: %d items", len(res.Items))
	}
	from, to := base.Add(time.Minute), base.Add(2*time.Minute)
	res, _ = list.Execute(ctx, queries.ListMessages{Principal: readAll, CreatedFrom: &from, CreatedTo: &to})
	if len(res.Items) != 1 || res.Items[0].CreatedAt != from {
		t.Errorf("time filter: %+v", res.Items)
	}
	if _, err := list.Execute(ctx, queries.ListMessages{Principal: readAll, Status: "nope"}); err == nil {
		t.Error("an unknown status must fail")
	}
	// A page token works with the same filters and fails with other filters.
	size := 1
	first, err := list.Execute(ctx, queries.ListMessages{Principal: readAll, PageSize: &size, Status: "sent"})
	if err != nil || first.NextPageToken == "" || len(first.Items) != 1 {
		t.Fatalf("first page = %+v %v", first, err)
	}
	second, err := list.Execute(ctx, queries.ListMessages{Principal: readAll, PageSize: &size, Status: "sent", PageToken: first.NextPageToken})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID == first.Items[0].ID || second.NextPageToken != "" {
		t.Fatalf("second page = %+v %v", second, err)
	}
	for name, q := range map[string]queries.ListMessages{
		"other status": {Principal: readAll, PageSize: &size, Status: "failed", PageToken: first.NextPageToken},
		"no status":    {Principal: readAll, PageSize: &size, PageToken: first.NextPageToken},
		"other app":    {Principal: appRead, PageSize: &size, Status: "sent", PageToken: first.NextPageToken},
		"time filter":  {Principal: readAll, PageSize: &size, Status: "sent", CreatedFrom: &from, PageToken: first.NextPageToken},
	} {
		_, err := list.Execute(ctx, q)
		if pe, ok := apperrors.AsProblem(err); !ok || pe.Status != 400 || pe.Code != queries.CodeInvalidPageToken {
			t.Errorf("%s: error = %v, want 400 invalid_page_token", name, err)
		}
	}
}
