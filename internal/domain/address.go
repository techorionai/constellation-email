package domain

import (
	"net/mail"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxAddressLength is the largest length of an address, in characters.
const MaxAddressLength = 254

// AddressKey returns the key of the unique index of an address: the address in
// lower case.
func AddressKey(address string) string { return strings.ToLower(address) }

// CheckAddress checks that v is one plain address with no display name. The
// errors have no value of the request. ptr is the JSON Pointer of the field.
func CheckAddress(ptr, v string) []FieldError {
	if v == "" {
		return []FieldError{{Field: ptr, Code: CodeRequired, Message: "The email address is required."}}
	}
	if utf8.RuneCountInString(v) > MaxAddressLength {
		return []FieldError{{Field: ptr, Code: CodeTooLong, Message: "The email address has a maximum of 254 characters."}}
	}
	// The value must be the plain address. A display name, a comment, or a
	// quoted part changes the text that ParseAddress returns.
	addr, err := mail.ParseAddress(v)
	if !safeText(v) || err != nil || addr.Name != "" || addr.Address != v {
		return []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: "The email address must be one address with no display name."}}
	}
	return nil
}

// safeText tells whether v is valid UTF-8 with no control character and no
// space character. The database cannot keep U+0000.
func safeText(v string) bool {
	if !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// domainOf returns the text after the last @ of an address, or an empty text.
func domainOf(address string) string {
	i := strings.LastIndexByte(address, '@')
	if i < 0 {
		return ""
	}
	return address[i+1:]
}
