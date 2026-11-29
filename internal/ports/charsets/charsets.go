// Package charsets is the port of the decoder of the character sets of a
// message. The domain parser takes the method Reader as its charset function. An
// adapter implements the port. The domain stays free of the code of the
// character set tables.
package charsets

import "io"

// Decoder gives a reader that decodes a character set to UTF-8.
type Decoder interface {
	// Reader returns a reader of the UTF-8 form of r for the named charset. It
	// returns an error for a charset that it does not know.
	Reader(charset string, r io.Reader) (io.Reader, error)
}
