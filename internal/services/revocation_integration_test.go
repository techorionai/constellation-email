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
	valkeygo "github.com/valkey-io/valkey-go"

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

// R8 (issue 10): the Valkey user of the email service cannot consume the stream
// of the identity service. XREADGROUP and XACK give NOPERM. The listener can
// still read the stream with XRANGE. A real Valkey server does the check.
func TestRevocationR8_UserCannotConsumeIdentityStream(t *testing.T) {
	const stream = "events.stream:identity"
	ctx := context.Background()
	admin := env.ValkeyAdmin(t)
	group := "r8-" + uuid.NewString()
	if err := admin.Do(ctx, admin.B().XgroupCreate().Key(stream).Group(group).Id("$").Mkstream().Build()).Error(); err != nil {
		t.Fatalf("make the group as admin: %v", err)
	}
	t.Cleanup(func() {
		_ = admin.Do(ctx, admin.B().XgroupDestroy().Key(stream).Group(group).Build()).Error()
	})
	revokeEntry(t, uuid.NewString())

	user, pw := env.NewValkeyACLUser(t)
	c, err := valkeygo.NewClient(valkeygo.ClientOption{
		InitAddress: []string{env.ValkeyAddress(t)}, Username: user, Password: pw, DisableCache: true,
	})
	if err != nil {
		t.Fatalf("connect as the email user: %v", err)
	}
	t.Cleanup(c.Close)

	err = c.Do(ctx, c.B().Xreadgroup().Group(group, "evil").Count(10).Streams().Key(stream).Id(">").Build()).Error()
	if err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("XREADGROUP as the email user: want NOPERM, got %v", err)
	}
	err = c.Do(ctx, c.B().Xack().Key(stream).Group(group).Id("0-1").Build()).Error()
	if err == nil || !strings.Contains(err.Error(), "NOPERM") {
		t.Fatalf("XACK as the email user: want NOPERM, got %v", err)
	}
	entries, err := c.Do(ctx, c.B().Xrange().Key(stream).Start("-").End("+").Count(10).Build()).AsXRange()
	if err != nil {
		t.Fatalf("XRANGE as the email user: %v", err)
	}
	if len(entries) == 0 {
		t.Fatalf("XRANGE as the email user returned no entry")
	}
}
