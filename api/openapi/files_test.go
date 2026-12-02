package openapi_test

import (
	"os"
	"strings"
	"testing"

	"github.com/techorionai/constellation-platform-go/eventtypes"
	"github.com/techorionai/constellation-platform-go/manifest"

	"github.com/techorionai/constellation-email/api/openapi"
)

// U4: the embedded manifest and the embedded event type registration load with
// the checks of platform-go. The manifest has 10 permissions and 4 roles. The
// roles viewer and admin have email:message:read_all. The role sender does not.
// The registration has 7 event types.
func TestU4_EmbeddedFiles(t *testing.T) {
	perms, err := manifest.Load(openapi.Files, openapi.EmailManifestPath)
	if err != nil {
		t.Fatalf("manifest.Load: %v", err)
	}
	if perms.App != "email" || len(perms.Permissions) != 10 || len(perms.DefaultRoles) != 4 {
		t.Fatalf("manifest = %+v", perms)
	}
	const readAll = "email:message:read_all"
	has := map[string]bool{}
	for _, r := range perms.DefaultRoles {
		for _, p := range r.Permissions {
			if p == readAll {
				has[r.Key] = true
			}
		}
	}
	if !has["viewer"] || !has["admin"] || has["sender"] {
		t.Fatalf("roles with %s = %v", readAll, has)
	}

	reg, err := eventtypes.Load(openapi.Files, openapi.EmailEventTypesPath)
	if err != nil {
		t.Fatalf("eventtypes.Load: %v", err)
	}
	if reg.App != "email" || reg.Source != "/email" || len(reg.EventTypes) != 7 {
		t.Fatalf("registration: app = %q, source = %q, types = %v", reg.App, reg.Source, reg.Types())
	}
}

// The version file names the tag of the copied contract files.
func TestContractsVersion(t *testing.T) {
	raw, err := os.ReadFile("CONTRACTS_VERSION")
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(raw))
	if !strings.HasPrefix(v, "v") || strings.Count(v, ".") != 2 {
		t.Fatalf("CONTRACTS_VERSION = %q", v)
	}
	if v != "v0.19.0" { // U1
		t.Fatalf("CONTRACTS_VERSION = %q, want v0.19.0", v)
	}
}
