package archtest

import (
	"strings"
	"testing"
)

// R15: each forbidden prefix is refused by the rule of each of the 4 layers
// that the provider independence rule covers: the domain, the ports, the
// application layer, and the handlers. The packages are synthetic, so the test
// does not need the SDKs in go.mod.
func TestR15_EachForbiddenPrefixIsRefusedInEachLayer(t *testing.T) {
	rules := map[string]Rule{
		"domain":   LayerRule("../..", Domain),
		"ports":    LayerRule("../..", Ports),
		"app":      LayerRule("../..", App),
		"handlers": HandlersRule("../.."),
	}
	for _, name := range []string{
		"github.com/sendgrid/", "github.com/mailgun/", "github.com/keighl/postmark",
		"github.com/resend/", "gopkg.in/gomail.v2", "gopkg.in/mail.v2",
	} {
		found := false
		for _, f := range Forbidden {
			found = found || f == name
		}
		if !found {
			t.Errorf("forbidden.go does not have the prefix %q", name)
		}
	}
	for layer, r := range rules {
		for _, prefix := range Forbidden {
			path := prefix
			if !strings.HasSuffix(path, "/") {
				path += "/v1"
			} else {
				path += "sdk/v2"
			}
			p := listedPackage{ImportPath: path, Module: &struct{ Path string }{Path: strings.TrimSuffix(prefix, "/")}}
			if reason := refuse(p, r); !strings.Contains(reason, "forbidden prefix") {
				t.Errorf("layer %s: the package %s is not refused (%q)", layer, path, reason)
			}
		}
	}
}
