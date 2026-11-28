// Package indirectport is a fixture of a port that imports a helper that imports
// net/smtp.
package indirectport

import "github.com/techorionai/constellation-email/internal/archtest/testdata/helper"

// A is a value of the helper.
var A = helper.Auth
