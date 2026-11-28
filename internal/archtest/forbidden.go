// Package archtest checks the provider independence rule of the email service.
// The domain, the ports, the application layer, and the handlers import no
// provider SDK and no mail protocol library. Only internal/adapters/<provider>/
// and internal/services/ can import them. The package has the lists that the
// rule uses, and the function Check that tests the rule with go list.
//
// The depguard rules in .golangci.yml use the same lists. The test in
// lists_test.go makes sure that the two stay equal.
package archtest

// Forbidden is the list of the import path prefixes of the provider SDKs and
// the mail protocol libraries. All 4 layers deny each prefix: the domain, the
// ports, the application layer, and the handlers.
//
// A new provider needs a new prefix in this list and in the deny list of each
// of the 4 layer rules in .golangci.yml.
var Forbidden = []string{
	"github.com/aws/",
	"net/smtp",
	"github.com/wneessen/go-mail",
	"github.com/emersion/",
	"github.com/jordan-wright/email",
}
