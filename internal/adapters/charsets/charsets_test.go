package charsets_test

import (
	"io"
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/adapters/charsets"
	portcharsets "github.com/techorionai/constellation-email/internal/ports/charsets"
	"github.com/techorionai/constellation-email/internal/ports/charsets/charsetstest"
)

// U10: the adapter through the port.
func TestU10_Charsets(t *testing.T) {
	var d portcharsets.Decoder = charsets.New()
	for _, tc := range []struct{ cs, in, want string }{
		{"windows-1252", "caf\xe9 \x80", "café €"},
		{"iso-2022-jp", "\x1b$B$3$s$K$A$O\x1b(B", "こんにちは"},
		{"gb2312", "\xc4\xe3\xba\xc3", "你好"},
		{"UTF-8", "abc", "abc"},
	} {
		r, err := d.Reader(tc.cs, strings.NewReader(tc.in))
		if err != nil {
			t.Errorf("%s: %v", tc.cs, err)
			continue
		}
		got, _ := io.ReadAll(r)
		if string(got) != tc.want {
			t.Errorf("%s: %q, want %q", tc.cs, got, tc.want)
		}
	}
	if _, err := d.Reader("x-no-such-charset", strings.NewReader("a")); err == nil {
		t.Error("an unknown charset gave no error")
	}
}

// R1: the contract suite of the port.
func TestCharsetsContract(t *testing.T) {
	charsetstest.Run(t, charsetstest.Harness{
		Decoder: charsets.New(),
		Aliases: []charsetstest.Alias{{Name: "latin1", Canonical: "windows-1252"}, {Name: "ascii", Canonical: "us-ascii"}},
	})
}
