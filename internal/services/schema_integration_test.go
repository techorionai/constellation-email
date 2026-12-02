//go:build integration

package services_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/techorionai/constellation-email/api/openapi"
	"github.com/techorionai/constellation-email/internal/adapters/smtp/smtptest"
	"github.com/techorionai/constellation-email/resources/test/testserver"
)

var (
	specOnce   sync.Once
	specSchema *jsonschema.Compiler
	specErr    error
)

// messageSchema compiles the schema Message of the embedded OpenAPI file. The
// other schemas of components/schemas are in the same resource, so the references
// resolve.
func messageSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	specOnce.Do(func() {
		var doc map[string]any
		if specErr = yaml.Unmarshal(openapi.Spec, &doc); specErr != nil {
			return
		}
		raw, err := json.Marshal(map[string]any{"components": map[string]any{"schemas": doc["components"].(map[string]any)["schemas"]}})
		if err != nil {
			specErr = err
			return
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			specErr = err
			return
		}
		specSchema = jsonschema.NewCompiler()
		specErr = specSchema.AddResource("mem:///openapi.json", inst)
	})
	if specErr != nil {
		t.Fatal(specErr)
	}
	s, err := specSchema.Compile("mem:///openapi.json#/components/schemas/Message")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// assertMessageSchema checks a Message body with the schema of the OpenAPI file.
func assertMessageSchema(t *testing.T, raw []byte) {
	t.Helper()
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("the body is not JSON: %v", err)
	}
	if err := messageSchema(t).Validate(inst); err != nil {
		t.Fatalf("the body does not match the schema Message: %v\n%s", err, raw)
	}
}

// keys returns the top-level keys of a JSON object.
func keys(t *testing.T, raw []byte) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// headerOf returns the Message-ID header of a raw message.
func headerOf(t *testing.T, raw []byte) string {
	t.Helper()
	for _, line := range strings.Split(string(raw), "\r\n") {
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Message-ID: "); ok {
			return strings.TrimSpace(v)
		}
	}
	t.Fatalf("the message has no Message-ID header")
	return ""
}

func headerValue(t *testing.T, raw []byte) string {
	t.Helper()
	var h string
	if err := json.Unmarshal(keys(t, raw)["messageIdHeader"], &h); err != nil {
		t.Fatalf("messageIdHeader: %v", err)
	}
	return h
}

// I1: a send through SMTP. After the status sent, Messages_get has the field with
// the Message-ID of the message in Mailpit. I4: Messages_list has the same value.
// I5: a replay of Messages_send has the field. I2: the 202 response of the first
// send has no field. All bodies pass the schema check.
func TestMessageIDHeaderI1_I2_I4_I5_SMTP(t *testing.T) {
	srv := sendReady(t, testserver.WithSMTPAddr(env.Mailpit.SMTPAddr))
	subject := "mid-" + token8(t)
	key := "key-" + token8(t)
	body := contentRequest(subject)
	first := postMessage(t, srv, senderToken(t), body, key)
	if first.Status != http.StatusAccepted {
		t.Fatalf("send: %d %s", first.Status, first.Body)
	}
	assertMessageSchema(t, first.Body)
	var m sentMessage
	first.JSON(t, &m)
	if m.Status == "queued" { // I2
		if _, ok := keys(t, first.Body)["messageIdHeader"]; ok {
			t.Fatalf("the 202 response has messageIdHeader: %s", first.Body)
		}
	}
	got := env.Mailpit.WaitForSubject(t, subject, 1, 30*time.Second)
	want := headerOf(t, got[0].Raw)
	waitStatus(t, srv, m.ID, "sent", 30*time.Second)

	resp := srv.Do(t, http.MethodGet, "/v1/messages/"+m.ID, senderToken(t), nil)
	assertMessageSchema(t, resp.Body)
	if h := headerValue(t, resp.Body); h != want { // I1
		t.Fatalf("messageIdHeader = %q, Mailpit = %q", h, want)
	}

	list := srv.Do(t, http.MethodGet, "/v1/messages?pageSize=50", senderToken(t), nil) // I4
	var page struct {
		Items []json.RawMessage `json:"items"`
	}
	list.JSON(t, &page)
	found := false
	for _, it := range page.Items {
		var id struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(it, &id); err != nil {
			t.Fatal(err)
		}
		if id.ID != m.ID {
			continue
		}
		found = true
		assertMessageSchema(t, it)
		if h := headerValue(t, it); h != want {
			t.Fatalf("list: messageIdHeader = %q, want %q", h, want)
		}
	}
	if !found {
		t.Fatalf("the list has no message %s", m.ID)
	}

	replay := postMessage(t, srv, senderToken(t), body, key) // I5
	if replay.Status != http.StatusAccepted {
		t.Fatalf("replay: %d %s", replay.Status, replay.Body)
	}
	assertMessageSchema(t, replay.Body)
	if h := headerValue(t, replay.Body); h != want {
		t.Fatalf("replay: messageIdHeader = %q, want %q", h, want)
	}
}

// I3: a send with the SES adapter. The API value equals the stored value of the
// send result.
func TestMessageIDHeaderI3_SES(t *testing.T) {
	s := startSES(t)
	m, _ := s.send(t)
	var stored string
	if err := s.srv.Pool(t).QueryRow(t.Context(), `SELECT message_id_header FROM messages WHERE id = $1`, m.ID).Scan(&stored); err != nil || stored == "" {
		t.Fatalf("the stored header: %q, %v", stored, err)
	}
	resp := s.srv.Do(t, http.MethodGet, "/v1/messages/"+m.ID, senderToken(t), nil)
	assertMessageSchema(t, resp.Body)
	if h := headerValue(t, resp.Body); h != stored {
		t.Fatalf("messageIdHeader = %q, stored = %q", h, stored)
	}
}

// I6: the SMTP server rejects all recipients at RCPT with a permanent reply. The
// message is failed. The body has no messageIdHeader and no sentAt.
func TestMessageIDHeaderI6_FullRejection(t *testing.T) {
	provider := smtptest.Start(t, smtptest.Options{Rcpt: func(string) string {
		return "550 5.1.1 Recipient address rejected: User unknown"
	}})
	host, port := provider.Addr()
	srv := sendReady(t, testserver.WithSMTPAddr(host+":"+strconv.Itoa(port)))
	m := mustSend(t, srv, contentRequest("i6-"+token8(t)))
	waitStatus(t, srv, m.ID, "failed", 30*time.Second)
	resp := srv.Do(t, http.MethodGet, "/v1/messages/"+m.ID, senderToken(t), nil)
	assertMessageSchema(t, resp.Body)
	k := keys(t, resp.Body)
	if _, ok := k["messageIdHeader"]; ok {
		t.Fatalf("the body has messageIdHeader: %s", resp.Body)
	}
	if v, ok := k["sentAt"]; ok && string(v) != "null" {
		t.Fatalf("the body has sentAt: %s", resp.Body)
	}
}
