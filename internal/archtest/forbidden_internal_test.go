package archtest

import (
	"sort"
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
	// The expected list is written out in full. A person who removes a prefix
	// from forbidden.go and from .golangci.yml must also change this list.
	want := []string{
		"github.com/aws/", "net/smtp", "github.com/wneessen/go-mail", "github.com/emersion/",
		"github.com/jordan-wright/email", "github.com/sendgrid/", "github.com/mailgun/",
		"github.com/keighl/postmark", "github.com/mrz1836/postmark", "github.com/resend/",
		"github.com/resendlabs/", "gopkg.in/gomail.v2", "gopkg.in/mail.v2", "github.com/go-gomail/",
		"github.com/go-mail/mail", "github.com/xhit/go-simple-mail", "github.com/mailjet/",
		"github.com/getbrevo/", "github.com/mailersend/", "github.com/sparkpost/",
	}
	got := append([]string{}, Forbidden...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("forbidden.go has\n%v\nwant\n%v", got, want)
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
