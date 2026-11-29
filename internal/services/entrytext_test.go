package services_test

import (
	"regexp"
	"strings"
	"testing"
)

var uuidPattern = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// maskUUIDs replaces each UUID in the text with a fixed mark. A random ID can
// hold a hexadecimal text, for example "bcc", so a search must not see it.
func maskUUIDs(text string) string { return uuidPattern.ReplaceAllString(text, "<id>") }

// entryHas reports whether the text of an audit entry has the needle. It ignores
// the case and the UUIDs.
func entryHas(text, needle string) bool {
	return strings.Contains(strings.ToLower(maskUUIDs(text)), strings.ToLower(needle))
}

// U1: the UUID mask and the search of the header injection check.
func TestU1_EntrySearchIgnoresUUIDs(t *testing.T) {
	withID := `{"requestid":"01a2244f-d1d4-7bcc-9efe-13931b5c317a","target":"01A22574-57B3-79D5-9671-73BCC0A5F896"}`
	if entryHas(withID, "bcc:") || entryHas(withID, "bcc") {
		t.Errorf("the search found a match in a UUID: %s", maskUUIDs(withID))
	}
	injected := `{"detail":"Bcc: v@evil.example","requestid":"01a2244f-d1d4-7bcc-9efe-13931b5c317a"}`
	if !entryHas(injected, "bcc:") || !entryHas(injected, "evil.example") {
		t.Errorf("the search did not find the injected header: %s", maskUUIDs(injected))
	}
}
