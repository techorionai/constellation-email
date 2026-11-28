package domain

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the sender rule fields. They are the limits of the contract.
const (
	MinRuleValueLength = 3
	MaxRuleValueLength = 254
	MaxAppKeyLength    = 32
)

// Kinds of a sender rule.
const (
	KindDomain  = "domain"
	KindAddress = "address"
)

// SenderRule lets an app send from a domain or from an address. Value is in
// lower case.
type SenderRule struct {
	ID        string
	App       string
	Kind      string
	Value     string
	CreatedAt time.Time
}

// NewSenderRuleInput is the input to create a sender rule.
type NewSenderRuleInput struct {
	App   string
	Kind  string
	Value string
}

// Validate checks the input and returns the input with the value in lower case.
// It returns one error for each incorrect field. The errors have no value of
// the request, because a value can be an address.
func (in NewSenderRuleInput) Validate() (NewSenderRuleInput, *Violation) {
	var errs []FieldError
	if !validAppKey(in.App) {
		errs = append(errs, FieldError{Field: "/app", Code: CodeInvalidValue, Message: "The app must be an app key of 1 to 32 characters."})
	}
	in.Value = strings.ToLower(in.Value)
	switch in.Kind {
	case KindDomain:
		errs = append(errs, checkRuleDomain("/value", in.Value)...)
	case KindAddress:
		errs = append(errs, checkRuleAddress("/value", in.Value)...)
	default:
		errs = append(errs, FieldError{Field: "/kind", Code: CodeInvalidValue, Message: "The kind must be domain or address."})
	}
	return in, newViolation(CodeValidationFailed, errs)
}

func checkRuleLength(ptr, v string) []FieldError {
	n := utf8.RuneCountInString(v)
	switch {
	case n < MinRuleValueLength:
		return []FieldError{{Field: ptr, Code: CodeTooShort, Message: "The value has a minimum of 3 characters."}}
	case n > MaxRuleValueLength:
		return []FieldError{{Field: ptr, Code: CodeTooLong, Message: "The value has a maximum of 254 characters."}}
	}
	return nil
}

// checkRuleDomain checks a domain in ASCII form. A Unicode domain gives an
// error. The caller must send the IDNA ASCII form (xn--).
func checkRuleDomain(ptr, v string) []FieldError {
	if errs := checkRuleLength(ptr, v); len(errs) > 0 {
		return errs
	}
	bad := []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: "The value must be a domain in ASCII form, for example example.com. Use the xn-- form for a Unicode domain."}}
	labels := strings.Split(v, ".")
	if len(labels) < 2 {
		return bad
	}
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return bad
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return bad
			}
		}
	}
	return nil
}

func checkRuleAddress(ptr, v string) []FieldError {
	if errs := checkRuleLength(ptr, v); len(errs) > 0 {
		return errs
	}
	if errs := CheckAddress(ptr, v); len(errs) > 0 {
		return errs
	}
	// The domain part of an address rule has the same form as a domain rule.
	if errs := checkRuleDomain(ptr, domainOf(v)); len(errs) > 0 {
		return []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: "The value must be an address with a domain in ASCII form. Use the xn-- form for a Unicode domain."}}
	}
	return nil
}

func validAppKey(s string) bool {
	if s == "" || len(s) > MaxAppKeyLength || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// SenderAllowed tells whether a rule lets the sender use from. A rule of the
// kind address must equal from. A rule of the kind domain must equal the text
// after the last @ of from. The match is exact, with no case. It has no
// subdomain match and no suffix match. The case rule is the ASCII rule only,
// because a Unicode rule maps some non-ASCII letters to ASCII letters (for
// example U+0130 to "i"), and a domain with such a letter would match a rule of
// another domain. The caller gives the rules of one app.
func SenderAllowed(rules []SenderRule, from string) bool {
	from = asciiLower(from)
	domain := domainOf(from)
	for _, r := range rules {
		value := asciiLower(r.Value)
		switch r.Kind {
		case KindAddress:
			if value == from {
				return true
			}
		case KindDomain:
			if domain != "" && value == domain {
				return true
			}
		}
	}
	return false
}

// asciiLower changes the letters A to Z to a to z and keeps each other byte.
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
