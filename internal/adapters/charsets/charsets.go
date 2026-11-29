// Package charsets is the adapter of the port charsets.Decoder. It uses the
// character set tables of golang.org/x/text (decision D11). The standard library
// decodes only UTF-8, US-ASCII, and ISO-8859-1 in a header. Mail from customers
// uses other character sets, for example Windows-1252 and ISO-2022-JP.
package charsets

import (
	"errors"
	"io"

	"golang.org/x/text/encoding/htmlindex"

	portcharsets "github.com/techorionai/constellation-email/internal/ports/charsets"
)

// Decoder decodes the character sets of the WHATWG encoding standard.
type Decoder struct{}

var _ portcharsets.Decoder = Decoder{}

// New makes a decoder.
func New() Decoder { return Decoder{} }

// ErrUnknown means that the character set is not known.
var ErrUnknown = errors.New("the character set is not known")

// Reader returns a reader of the UTF-8 form of r.
func (Decoder) Reader(charset string, r io.Reader) (io.Reader, error) {
	enc, err := htmlindex.Get(charset)
	if err != nil {
		return nil, ErrUnknown
	}
	return enc.NewDecoder().Reader(r), nil
}
