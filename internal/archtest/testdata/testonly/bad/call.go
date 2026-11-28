// Package bad is a fixture. A file that is not test code calls the test options.
package bad

import (
	"github.com/techorionai/constellation-email/internal/adapters/ses"
	snsadapter "github.com/techorionai/constellation-email/internal/adapters/sns"
)

var (
	_ = snsadapter.WithTestTrust
	_ = ses.WithEmulatorMessageID
)
