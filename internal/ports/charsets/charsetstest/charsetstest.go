// Package charsetstest is the contract test suite of the port charsets.Decoder.
// Each adapter calls Run in its tests with a Harness. The cases are C1 to C6 of
// the plan (review finding R1).
package charsetstest

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/techorionai/constellation-email/internal/ports/charsets"
)

// Alias is a second name of a character set. The decoder must give the same
// text for Name and for Canonical.
type Alias struct {
	Name      string
	Canonical string
}

// Harness connects the suite to an adapter.
type Harness struct {
	// Decoder is the decoder under test.
	Decoder charsets.Decoder
	// Aliases are names that the adapter treats as another name of a character
	// set that it knows. The list can be empty.
	Aliases []Alias
	// Unknown is a name that the adapter does not know. The suite uses a default
	// if it is empty.
	Unknown string
}

func decode(t *testing.T, d charsets.Decoder, name string, in []byte) ([]byte, error) {
	t.Helper()
	r, err := d.Reader(name, bytes.NewReader(in))
	if err != nil {
		return nil, err
	}
	if r == nil {
		t.Fatalf("%s: the reader is nil and the error is nil", name)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("%s: read: %v", name, err)
	}
	return out, nil
}

// Run runs the cases C1 to C6.
func Run(t *testing.T, h Harness) {
	t.Helper()
	d := h.Decoder
	unknown := h.Unknown
	if unknown == "" {
		unknown = "x-no-such-charset"
	}

	// C1: known_charsets. The names that the parser uses most are known, and they
	// give UTF-8.
	t.Run("C1_known_charsets", func(t *testing.T) {
		for _, tc := range []struct{ name, in, want string }{
			{"windows-1252", "caf\xe9 \x80", "café €"},
			{"iso-8859-1", "caf\xe9", "café"},
			{"utf-8", "café €", "café €"},
			{"us-ascii", "abc", "abc"},
		} {
			got, err := decode(t, d, tc.name, []byte(tc.in))
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
				continue
			}
			if string(got) != tc.want {
				t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
			}
		}
	})

	// C2: name_case. The name has no case.
	t.Run("C2_name_case", func(t *testing.T) {
		for _, name := range []string{"WINDOWS-1252", "Windows-1252", "windows-1252"} {
			got, err := decode(t, d, name, []byte("caf\xe9"))
			if err != nil || string(got) != "café" {
				t.Errorf("%s: %q, %v, want \"café\"", name, got, err)
			}
		}
	})

	// C3: aliases. A name and its alias give the same text.
	t.Run("C3_aliases", func(t *testing.T) {
		in := []byte("caf\xe9 \x80 \xff")
		for _, a := range h.Aliases {
			want, err := decode(t, d, a.Canonical, in)
			if err != nil {
				t.Errorf("%s: %v", a.Canonical, err)
				continue
			}
			got, err := decode(t, d, a.Name, in)
			if err != nil || !bytes.Equal(got, want) {
				t.Errorf("%s: %q, %v, want the text of %s: %q", a.Name, got, err, a.Canonical, want)
			}
		}
	})

	// C4: unknown_charset. An unknown name gives an error and no reader.
	t.Run("C4_unknown_charset", func(t *testing.T) {
		for _, name := range []string{unknown, "", "utf-8-no", strings.Repeat("a", 1000)} {
			r, err := d.Reader(name, strings.NewReader("a"))
			if err == nil {
				t.Errorf("%q: no error", name)
			}
			if r != nil {
				t.Errorf("%q: the reader is not nil with an error", name)
			}
		}
	})

	// C5: invalid_bytes. A byte that is not valid in the character set does not
	// stop the reader and does not give invalid UTF-8.
	t.Run("C5_invalid_bytes", func(t *testing.T) {
		for _, name := range []string{"utf-8", "windows-1252", "us-ascii"} {
			in := []byte("a\xff\xfe\x81b\xc3")
			got, err := decode(t, d, name, in)
			if err != nil {
				t.Errorf("%s: %v", name, err)
				continue
			}
			if !utf8.Valid(got) {
				t.Errorf("%s: the output is not valid UTF-8: %q", name, got)
			}
		}
	})

	// C6: stream. The reader works with an empty input, with 1 byte for each read,
	// and with a large input.
	t.Run("C6_stream", func(t *testing.T) {
		if got, err := decode(t, d, "windows-1252", nil); err != nil || len(got) != 0 {
			t.Errorf("empty input: %q, %v", got, err)
		}
		r, err := d.Reader("windows-1252", iotest.OneByteReader(strings.NewReader("caf\xe9")))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(r); err != nil || string(got) != "café" {
			t.Errorf("one byte reader: %q, %v", got, err)
		}
		big := bytes.Repeat([]byte("caf\xe9 "), 1<<18)
		got, err := decode(t, d, "windows-1252", big)
		if err != nil || string(got) != strings.Repeat("café ", 1<<18) {
			t.Errorf("large input: %d bytes, %v", len(got), err)
		}
	})
}
