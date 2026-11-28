// Package domain holds the rules of the email service: templates, sender
// rules, suppressions, address checks, and the render of a template. It imports
// the standard library only, and no mail protocol package. The test in
// internal/archtest and the depguard rules of .golangci.yml enforce this.
package domain

import "strings"

// Codes of the field errors and of the Problem of a check.
const (
	CodeValidationFailed         = "validation_failed"
	CodeTemplateSyntaxInvalid    = "template_syntax_invalid"
	CodeTemplateVariablesInvalid = "template_variables_invalid"

	CodeRequired     = "required"
	CodeTooLong      = "too_long"
	CodeTooShort     = "too_short"
	CodeTooMany      = "too_many"
	CodeInvalidValue = "invalid_value"
	CodeDuplicate    = "duplicate"
	CodeUnknown      = "unknown"
)

// FieldError is one incorrect field of a request. Field is a JSON Pointer. The
// message has no value of the request.
type FieldError struct {
	Field   string
	Code    string
	Message string
}

// Violation is a failed check. Code is the code of the Problem: one of the
// codes CodeValidationFailed, CodeTemplateSyntaxInvalid, and
// CodeTemplateVariablesInvalid. Fields can be empty.
type Violation struct {
	Code   string
	Fields []FieldError
}

// Error returns the code and the fields. The text has no value of the request.
func (v *Violation) Error() string {
	var b strings.Builder
	b.WriteString(v.Code)
	for _, f := range v.Fields {
		b.WriteString(" ")
		b.WriteString(f.Field)
	}
	return b.String()
}

// newViolation returns nil when fields is empty.
func newViolation(code string, fields []FieldError) *Violation {
	if len(fields) == 0 {
		return nil
	}
	return &Violation{Code: code, Fields: fields}
}
