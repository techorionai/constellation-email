package domain

import "unicode/utf8"

// MaxHeaderLength is the largest length of a header value, in characters.
const MaxHeaderLength = 998

// CheckHeaderValue checks the text that goes into a mail header, for example a
// subject. It refuses an empty value, a value of more than 998 characters, and
// each character from U+0000 to U+001F and U+007F. A tab is U+0009, so it is
// refused. The error text has no part of the value.
func CheckHeaderValue(s string) error {
	switch {
	case s == "":
		return errHeaderEmpty
	case !utf8.ValidString(s):
		return errHeaderInvalid
	case utf8.RuneCountInString(s) > MaxHeaderLength:
		return errHeaderLong
	}
	for _, r := range s {
		if r <= 0x1F || r == 0x7F {
			return errHeaderControl
		}
	}
	return nil
}

type headerError string

func (e headerError) Error() string { return string(e) }

const (
	errHeaderEmpty   headerError = "the header value is empty"
	errHeaderInvalid headerError = "the header value is not valid UTF-8"
	errHeaderLong    headerError = "the header value is longer than 998 characters"
	errHeaderControl headerError = "the header value has a control character"
	errHeaderLine    headerError = "a header line is longer than 998 octets"
	errThreadingID   headerError = "the message ID has a space or is longer than 997 octets"
)
