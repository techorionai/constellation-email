// Package xdomain is a fixture of a domain package that imports a golang.org/x
// module.
package xdomain

import "golang.org/x/text/unicode/norm"

// Form is the value that the fixture uses.
var Form = norm.NFC
