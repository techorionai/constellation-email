//go:build integration

package services_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/techorionai/constellation-email/resources/test/testserver"
)

// revokeEntry writes the event identity.api_token.revoked for the token to the
// event stream of the identity service, as the identity service does.
func revokeEntry(t *testing.T, tokenID string) {
	t.Helper()
	ev, err := json.Marshal(map[string]any{
		"specversion": "1.0", "id": uuid.NewString(), "source": "/identity", "type": "identity.api_token.revoked",
		"time": time.Now().UTC().Format(time.RFC3339Nano), "datacontenttype": "application/json",
		"data": map[string]string{"tokenId": tokenID, "userId": uuid.NewString(), "reason": "admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	admin := env.ValkeyAdmin(t)
	cmd := admin.B().Xadd().Key("events.stream:identity").Id("*").FieldValue().FieldValue("event", string(ev)).Build()
	if err := admin.Do(context.Background(), cmd).Error(); err != nil {
		t.Fatalf("write the revoke entry: %v", err)
	}
}

// I5 (issue 10): a revoke event stops the API token within 3 seconds, before the
// cache TTL. The log has no token value and no token ID.
func TestRevocationI5_RevokeEventStopsToken(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	srv := started(t, testserver.WithLogger(logger))
	value, id := env.APIToken(t, "email:viewer")
	wantStatus(t, "before the revoke", srv.Do(t, http.MethodGet, "/v1/templates", value, nil), http.StatusOK)
	wantStatus(t, "cached", srv.Do(t, http.MethodGet, "/v1/templates", value, nil), http.StatusOK)

	revokeEntry(t, id)
	deadline := time.Now().Add(3 * time.Second)
	for {
		status := srv.Do(t, http.MethodGet, "/v1/templates", value, nil).Status
		if status == http.StatusUnauthorized {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the token still works 3 seconds after the revoke event, status = %d", status)
		}
		time.Sleep(100 * time.Millisecond)
	}
	logs := capture.Text()
	if strings.Contains(logs, value) || strings.Contains(logs, id) {
		t.Fatalf("the log has the token value or the token ID")
	}
}

// I6 (issue 10): the service starts with the listener and the Valkey user with
// the ACL of production. The listener gets no NOPERM error.
func TestRevocationI6_StartsWithACLUser(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	user, pw := env.NewValkeyACLUser(t)
	srv := started(t, testserver.WithLogger(logger), testserver.WithValkeyUser(user, pw))
	time.Sleep(2 * time.Second)
	if srv.Ready() != http.StatusOK {
		t.Fatalf("readyz = %d", srv.Ready())
	}
	logs := capture.Text()
	if strings.Contains(logs, "NOPERM") || strings.Contains(logs, "cannot read the identity stream") {
		t.Fatalf("the log has a Valkey permission error:\n%s", logs)
	}
}

// I8 (issue 10): the listener cannot read the stream. The service is ready, it
// serves requests, and the log has the warning of the listener.
func TestRevocationI8_ListenerCannotReadStream(t *testing.T) {
	logger, capture := testserver.NewLogCapture()
	user, pw := env.NewValkeyACLUserWithout(t, "+xinfo|stream", "+xrange")
	srv := started(t, testserver.WithLogger(logger), testserver.WithValkeyUser(user, pw))
	wantStatus(t, "read", srv.Do(t, http.MethodGet, "/v1/templates", adminToken(t), nil), http.StatusOK)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(capture.Text(), "cannot read the identity stream") {
		if time.Now().After(deadline) {
			t.Fatalf("the log has no warning of the listener:\n%s", capture.Text())
		}
		time.Sleep(100 * time.Millisecond)
	}
	if srv.Ready() != http.StatusOK {
		t.Fatalf("readyz = %d", srv.Ready())
	}
}
