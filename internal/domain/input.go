package domain

import (
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Limits of the send request. They are the limits of the contract.
const (
	MaxSendVariables     = 50
	MaxVariableValue     = 10000
	MaxReferences        = 100
	MaxDisplayNameLength = 100
	// MaxSendDelay is the largest distance of the send time from the time of the
	// request.
	MaxSendDelay = 7 * 24 * time.Hour
)

// TemplateRef is the template part of a send request.
type TemplateRef struct {
	Key       string
	Variables map[string]string
}

// ContentInput is the content part of a send request.
type ContentInput struct {
	Subject string
	Text    string
	// HTML is nil when the request has no HTML part.
	HTML *string
}

// NewMessageInput is the input to send a message. Exactly one of Template and
// Content is set.
type NewMessageInput struct {
	From       string
	FromName   string
	ReplyTo    string
	To         []string
	Cc         []string
	Bcc        []string
	InReplyTo  string
	References []string
	Template   *TemplateRef
	Content    *ContentInput
}

// RecipientCount returns the number of recipients in total.
func (in NewMessageInput) RecipientCount() int { return len(in.To) + len(in.Cc) + len(in.Bcc) }

// Validate checks the limits of the contract and the text of each header
// value (decision D15, step 1 and decision D28). It returns the field errors of
// the code validation_failed. The errors have no value of the request.
func (in NewMessageInput) Validate() *Violation {
	var errs []FieldError
	errs = append(errs, CheckAddress("/from", in.From)...)
	if in.FromName != "" {
		if utf8.RuneCountInString(in.FromName) > MaxDisplayNameLength {
			errs = append(errs, FieldError{Field: "/fromName", Code: CodeTooLong, Message: "The display name has a maximum of 100 characters."})
		} else if err := CheckHeaderValue(in.FromName); err != nil {
			errs = append(errs, FieldError{Field: "/fromName", Code: CodeInvalidValue, Message: "The display name must have no control character."})
		}
	}
	if in.ReplyTo != "" {
		errs = append(errs, CheckAddress("/replyTo", in.ReplyTo)...)
	}
	if len(in.To) == 0 {
		errs = append(errs, FieldError{Field: "/to", Code: CodeRequired, Message: "The message needs 1 or more to recipients."})
	}
	if in.RecipientCount() > MaxRecipients {
		errs = append(errs, FieldError{Field: "/to", Code: CodeTooMany, Message: "The message has a maximum of 50 recipients in total."})
	}
	for _, list := range []struct {
		ptr   string
		items []string
	}{{"/to", in.To}, {"/cc", in.Cc}, {"/bcc", in.Bcc}} {
		for i, a := range list.items {
			errs = append(errs, CheckAddress(list.ptr+"/"+strconv.Itoa(i), a)...)
		}
	}
	if in.InReplyTo != "" {
		errs = append(errs, checkThreadingID("/threading/inReplyTo", in.InReplyTo)...)
	}
	if len(in.References) > MaxReferences {
		errs = append(errs, FieldError{Field: "/threading/references", Code: CodeTooMany, Message: "The thread has a maximum of 100 references."})
	}
	for i, ref := range in.References {
		errs = append(errs, checkThreadingID("/threading/references/"+strconv.Itoa(i), ref)...)
	}
	if t := in.Template; t != nil {
		errs = append(errs, checkVariables(t.Variables)...)
	}
	if c := in.Content; c != nil {
		if err := CheckHeaderValue(c.Subject); err != nil {
			errs = append(errs, FieldError{Field: "/content/subject", Code: CodeInvalidValue, Message: "The subject must have 1 to 998 characters and no control character."})
		}
		if len(c.Text) > MaxBodyLength {
			errs = append(errs, FieldError{Field: "/content/text", Code: CodeTooLong, Message: "The text part has a maximum of 1 MiB."})
		}
		if c.HTML != nil && len(*c.HTML) > MaxBodyLength {
			errs = append(errs, FieldError{Field: "/content/html", Code: CodeTooLong, Message: "The HTML part has a maximum of 1 MiB."})
		}
	}
	return newViolation(CodeValidationFailed, errs)
}

// checkThreadingID checks one message ID. The ID is one token with no space.
// The folding of BuildMessage puts it on a line of its own, with a space before
// it, so it has 997 octets or less.
func checkThreadingID(ptr, v string) []FieldError {
	if err := CheckHeaderValue(v); err != nil || len(v) > MaxHeaderLine-1 || strings.ContainsAny(v, " ") {
		return []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: "The message ID must have 1 to 997 octets, no space, and no control character."}}
	}
	return nil
}

func checkVariables(vars map[string]string) []FieldError {
	var errs []FieldError
	if len(vars) > MaxSendVariables {
		errs = append(errs, FieldError{Field: "/template/variables", Code: CodeTooMany, Message: "The template has a maximum of 50 variables."})
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := vars[name]
		// The name can be any text, so the error has the position of the
		// variables object and no name.
		if !variableNamePattern.MatchString(name) {
			errs = append(errs, FieldError{Field: "/template/variables", Code: CodeInvalidValue, Message: "A variable name must match ^[A-Za-z][A-Za-z0-9_]{0,63}$."})
			continue
		}
		if utf8.RuneCountInString(value) > MaxVariableValue {
			errs = append(errs, FieldError{Field: "/template/variables/" + name, Code: CodeTooLong, Message: "A variable value has a maximum of 10000 characters."})
		}
	}
	return errs
}

// CheckSendAt checks the send time of a request. A time in the past means that
// the service sends the message now. A time more than 7 days after now is not
// valid.
func CheckSendAt(at, now time.Time) *Violation {
	if at.Sub(now) > MaxSendDelay {
		return newViolation(CodeValidationFailed, []FieldError{{
			Field: "/sendAt", Code: CodeInvalidValue, Message: "The send time must be 7 days or less after the request.",
		}})
	}
	return nil
}
