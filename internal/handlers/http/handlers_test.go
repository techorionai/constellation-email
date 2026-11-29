package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/techorionai/constellation-platform-go/auth"
	platformmock "github.com/techorionai/constellation-platform-go/resources/test/mock"

	"github.com/techorionai/constellation-email/api/openapi"
	"github.com/techorionai/constellation-email/internal/app/commands"
	"github.com/techorionai/constellation-email/internal/domain"
	httpapi "github.com/techorionai/constellation-email/internal/handlers/http"
)

func mustTable(t *testing.T) httpapi.ScopeTable {
	t.Helper()
	table, err := httpapi.NewScopeTable(openapi.Spec)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// U5: the scope table of the embedded spec. Each route has the scope of the
// contract. A spec with no x-required-scopes is an error. A route with no entry
// gives 500.
func TestU5_ScopeTable(t *testing.T) {
	table := mustTable(t)
	want := map[string]string{
		"GET /v1/messages":                                  "email:message:read",
		"POST /v1/messages":                                 "email:message:send",
		"GET /v1/messages/{id}":                             "email:message:read",
		"GET /v1/sender-rules":                              "email:sender:read",
		"POST /v1/sender-rules":                             "email:sender:write",
		"DELETE /v1/sender-rules/{id}":                      "email:sender:write",
		"GET /v1/suppressions":                              "email:suppression:read",
		"POST /v1/suppressions":                             "email:suppression:write",
		"DELETE /v1/suppressions/{id}":                      "email:suppression:write",
		"POST /v1/suppressions:lookup":                      "email:suppression:read",
		"GET /v1/templates":                                 "email:template:read",
		"POST /v1/templates":                                "email:template:write",
		"GET /v1/templates/{id}":                            "email:template:read",
		"PATCH /v1/templates/{id}":                          "email:template:write",
		"DELETE /v1/templates/{id}":                         "email:template:write",
		"GET /v1/inbound-messages":                          "email:inbound:read",
		"GET /v1/inbound-messages/{id}":                     "email:inbound:read",
		"GET /v1/inbound-messages/{id}/raw":                 "email:inbound:read",
		"GET /v1/inbound-messages/{id}/attachments/{index}": "email:inbound:read",
	}
	// The provider webhook has no bearer token, so its entry has no scopes.
	const public = "POST /v1/provider-notifications/{provider}"
	if got, ok := table[public]; !ok || got == nil || len(got) != 0 {
		t.Errorf("%s: scopes = %v (present %v), want an empty list", public, got, ok)
	}
	if len(table) != len(want)+1 {
		t.Fatalf("the table has %d routes, want %d: %v", len(table), len(want)+1, table)
	}
	for route, scope := range want {
		if got := table[route]; len(got) != 1 || got[0] != scope {
			t.Errorf("%s: scopes = %v, want [%s]", route, got, scope)
		}
	}

	spec := "paths:\n  /v1/things:\n    get:\n      operationId: Things_list\n      x-required-scopes: []\n    post:\n      operationId: Things_create\n"
	_, err := httpapi.NewScopeTable([]byte(spec))
	if err == nil || !strings.Contains(err.Error(), "Things_list") || !strings.Contains(err.Error(), "Things_create") {
		t.Fatalf("error = %v, want both operations named", err)
	}

	srv := httpapi.New(httpapi.Deps{Verifier: &platformmock.Verifier{}, Scopes: httpapi.ScopeTable{}})
	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/templates", nil)
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Pragma") != "no-cache" {
		t.Fatalf("the 500 response has no no-store headers: %v", rec.Header())
	}
}

// U13: the route class from the scope table. The lookup of a suppression is a
// POST and it is a read route. The send of a message is a write route.
func TestU13_RouteClass(t *testing.T) {
	table := mustTable(t)
	for pattern, want := range map[string]httpapi.RouteClass{
		"POST /v1/suppressions:lookup": httpapi.ClassRead,
		"GET /v1/templates/{id}":       httpapi.ClassRead,
		"POST /v1/templates":           httpapi.ClassWrite,
		"POST /v1/messages":            httpapi.ClassWrite,
		"GET /v1/messages":             httpapi.ClassRead,
		"DELETE /v1/sender-rules/{id}": httpapi.ClassWrite,
	} {
		scopes, ok := table[pattern]
		if !ok {
			t.Fatalf("the scope table has no route %q", pattern)
		}
		if got := httpapi.ClassOf(scopes); got != want {
			t.Errorf("%s: class = %d, want %d", pattern, got, want)
		}
	}
	if err := httpapi.CheckAuditRoutes(table); err != nil {
		t.Fatalf("the audit data of the routes: %v", err)
	}
	// A new write route with no audit data, and an audit route that is a read
	// route, are errors.
	broken := httpapi.ScopeTable{}
	for k, v := range table {
		broken[k] = v
	}
	broken["POST /v1/things"] = []string{"email:thing:write"}
	broken["POST /v1/suppressions:lookup"] = []string{"email:suppression:write"}
	delete(broken, "POST /v1/templates")
	err := httpapi.CheckAuditRoutes(broken)
	if err == nil {
		t.Fatal("a table with a write route that has no audit data must fail")
	}
	for _, want := range []string{"POST /v1/things", "POST /v1/templates"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not name %q: %v", want, err)
		}
	}
}

// R2: a request that the token check or the scope check refuses does not take a
// slot of the template write limit. The slots are full, and the request gets
// its 401 or 403 at once. The check runs before the semaphore and before the
// body read.
func TestR2_RefusedRequestDoesNotWaitForSlot(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, httpapi.MaxConcurrentTemplateWrites)
	scopes := map[string][]string{"full": {"email:template:write"}, "none": {"email:template:read"}}
	api := httpapi.New(httpapi.Deps{
		CreateTemplate: exec[commands.CreateTemplate, domain.Template](func(context.Context, commands.CreateTemplate) (domain.Template, error) {
			entered <- struct{}{}
			<-release
			return domain.Template{}, nil
		}),
		Verifier: &platformmock.Verifier{VerifyFunc: func(_ context.Context, token string) (auth.Principal, error) {
			sc, ok := scopes[token]
			if !ok {
				return auth.Principal{}, auth.ErrInvalidToken
			}
			return auth.Principal{ID: "svc", Type: auth.PrincipalService, App: "helpdesk", Scopes: sc, ClientID: "svc"}, nil
		}},
		Scopes: mustTable(t),
	})
	h := api.Handler()
	do := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/templates",
			strings.NewReader(`{"key":"k","subject":"s","text":"t"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	var wg sync.WaitGroup
	for range httpapi.MaxConcurrentTemplateWrites {
		wg.Add(1)
		go func() { defer wg.Done(); do("full") }()
	}
	for range httpapi.MaxConcurrentTemplateWrites {
		<-entered
	}
	done := make(chan [2]int, 1)
	go func() { done <- [2]int{do("bad").Code, do("none").Code} }()
	select {
	case got := <-done:
		if got[0] != http.StatusUnauthorized || got[1] != http.StatusForbidden {
			t.Errorf("status = %v, want 401 and 403", got)
		}
	case <-time.After(5 * time.Second):
		t.Error("a refused request waited for a slot")
	}
	close(release)
	wg.Wait()
}
