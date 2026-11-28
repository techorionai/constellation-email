package domain

import (
	"fmt"
	htmltemplate "html/template"
	"regexp"
	"strings"
	"text/template"
	"text/template/parse"
	"time"
	"unicode/utf8"
)

// Limits of the template fields. They are the limits of the contract.
const (
	MaxKeyLength         = 64
	MaxDescriptionLength = 500
	MaxVariables         = 50
	MaxBodyLength        = 1 << 20
)

var (
	keyPattern          = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)
	variableNamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	linePattern         = regexp.MustCompile(`:(\d+):`)
)

// Names of the template fields. They are also the values of the changed field
// names in the audit details.
const (
	FieldDescription = "description"
	FieldSubject     = "subject"
	FieldText        = "text"
	FieldHTML        = "html"
	FieldVariables   = "variables"
)

// Variable is one variable of a template.
type Variable struct {
	Name     string
	Required bool
}

// Template is an email template. The subject and the text use text/template
// syntax. The HTML uses html/template syntax.
type Template struct {
	ID          string
	Key         string
	Description *string
	Subject     string
	Text        string
	// HTML is nil when the template has no HTML part.
	HTML      *string
	Variables []Variable
	CreatedAt time.Time
	UpdatedAt time.Time
}

// NewTemplateInput is the input to create a template.
type NewTemplateInput struct {
	Key         string
	Description *string
	Subject     string
	Text        string
	HTML        *string
	Variables   []Variable
}

// UpdateTemplateInput is the input to change a template. A nil field does not
// change. An empty string for HTML removes the HTML part.
type UpdateTemplateInput struct {
	Description *string
	Subject     *string
	Text        *string
	HTML        *string
	Variables   *[]Variable
}

// Empty tells whether the input has no field.
func (u UpdateTemplateInput) Empty() bool {
	return u.Description == nil && u.Subject == nil && u.Text == nil && u.HTML == nil && u.Variables == nil
}

// Validate checks the input of a create. It returns the field errors with the
// code validation_failed. Only if it has none, it parses the template and
// returns the errors with the code template_syntax_invalid.
func (in NewTemplateInput) Validate() *Violation {
	var errs []FieldError
	if !keyPattern.MatchString(in.Key) {
		errs = append(errs, FieldError{Field: "/key", Code: CodeInvalidValue, Message: "The key must match ^[a-z][a-z0-9_.-]{0,63}$."})
	}
	if in.HTML != nil && *in.HTML == "" {
		errs = append(errs, FieldError{Field: "/html", Code: CodeTooShort, Message: "The HTML part must have at least 1 character."})
	}
	t := Template{Key: in.Key, Description: in.Description, Subject: in.Subject, Text: in.Text, HTML: in.HTML, Variables: in.Variables}
	errs = append(errs, checkTemplateFields(t)...)
	if v := newViolation(CodeValidationFailed, errs); v != nil {
		return v
	}
	return ParseTemplate(t)
}

// Validate checks the fields of an update that are set, and the template that
// the update gives.
func (u UpdateTemplateInput) Validate(current Template) *Violation {
	var errs []FieldError
	merged := current.Apply(u)
	errs = append(errs, checkTemplateFields(merged)...)
	if v := newViolation(CodeValidationFailed, errs); v != nil {
		return v
	}
	return ParseTemplate(merged)
}

// checkTemplateFields checks the limits of the contract. A field error has a
// code and no value.
func checkTemplateFields(t Template) []FieldError {
	var errs []FieldError
	if t.Description != nil && utf8.RuneCountInString(*t.Description) > MaxDescriptionLength {
		errs = append(errs, FieldError{Field: "/description", Code: CodeTooLong, Message: "The description has a maximum of 500 characters."})
	}
	if err := CheckHeaderValue(t.Subject); err != nil {
		errs = append(errs, FieldError{Field: "/subject", Code: CodeInvalidValue, Message: "The subject must have 1 to 998 characters and no control character."})
	}
	switch {
	case t.Text == "":
		errs = append(errs, FieldError{Field: "/text", Code: CodeRequired, Message: "The text part must have at least 1 character."})
	case len(t.Text) > MaxBodyLength:
		errs = append(errs, FieldError{Field: "/text", Code: CodeTooLong, Message: "The text part has a maximum of 1 MiB."})
	case !utf8.ValidString(t.Text):
		errs = append(errs, FieldError{Field: "/text", Code: CodeInvalidValue, Message: "The text part must be valid UTF-8."})
	}
	if t.HTML != nil {
		switch {
		case len(*t.HTML) > MaxBodyLength:
			errs = append(errs, FieldError{Field: "/html", Code: CodeTooLong, Message: "The HTML part has a maximum of 1 MiB."})
		case !utf8.ValidString(*t.HTML):
			errs = append(errs, FieldError{Field: "/html", Code: CodeInvalidValue, Message: "The HTML part must be valid UTF-8."})
		}
	}
	if len(t.Variables) > MaxVariables {
		errs = append(errs, FieldError{Field: "/variables", Code: CodeTooMany, Message: "A template has a maximum of 50 variables."})
	}
	seen := map[string]bool{}
	for i, v := range t.Variables {
		ptr := fmt.Sprintf("/variables/%d/name", i)
		switch {
		case !variableNamePattern.MatchString(v.Name):
			errs = append(errs, FieldError{Field: ptr, Code: CodeInvalidValue, Message: "The name must match ^[A-Za-z][A-Za-z0-9_]{0,63}$."})
		case seen[v.Name]:
			errs = append(errs, FieldError{Field: ptr, Code: CodeDuplicate, Message: "The name is in the list more than one time."})
		}
		seen[v.Name] = true
	}
	return errs
}

// Apply returns the template with the changed fields. It does not change the
// time of the template. An empty HTML string removes the HTML part. An empty
// description removes the description.
func (t Template) Apply(u UpdateTemplateInput) Template {
	if u.Description != nil {
		t.Description = nil
		if *u.Description != "" {
			d := *u.Description
			t.Description = &d
		}
	}
	if u.Subject != nil {
		t.Subject = *u.Subject
	}
	if u.Text != nil {
		t.Text = *u.Text
	}
	if u.HTML != nil {
		t.HTML = nil
		if *u.HTML != "" {
			h := *u.HTML
			t.HTML = &h
		}
	}
	if u.Variables != nil {
		t.Variables = append([]Variable{}, (*u.Variables)...)
	}
	return t
}

// ChangedFields returns the names of the fields that the update changes, in the
// order description, subject, text, html, variables. A value is equal when the
// text is equal.
func ChangedFields(current Template, u UpdateTemplateInput) []string {
	next := current.Apply(u)
	var out []string
	if !equalPtr(current.Description, next.Description) {
		out = append(out, FieldDescription)
	}
	if current.Subject != next.Subject {
		out = append(out, FieldSubject)
	}
	if current.Text != next.Text {
		out = append(out, FieldText)
	}
	if !equalPtr(current.HTML, next.HTML) {
		out = append(out, FieldHTML)
	}
	if !equalVariables(current.Variables, next.Variables) {
		out = append(out, FieldVariables)
	}
	return out
}

func equalPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalVariables(a, b []Variable) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ParseTemplate parses the 3 parts of a template and checks the variables and
// the actions. The error code is template_syntax_invalid. A field error names
// the part and the line of the syntax error. The variables in the text must be
// in the list of the variables. The actions range, define, template, and block
// are not permitted. The functions are the functions of the standard library.
func ParseTemplate(t Template) *Violation {
	known := map[string]bool{}
	for _, v := range t.Variables {
		known[v.Name] = true
	}
	var errs []FieldError
	if s, err := template.New("subject").Option("missingkey=error").Parse(t.Subject); err != nil {
		errs = append(errs, parseError("/subject", "subject", err))
	} else {
		errs = append(errs, checkTree("/subject", "subject", s.Tree, len(s.Templates()), known)...)
	}
	if x, err := template.New("text").Option("missingkey=error").Parse(t.Text); err != nil {
		errs = append(errs, parseError("/text", "text", err))
	} else {
		errs = append(errs, checkTree("/text", "text", x.Tree, len(x.Templates()), known)...)
	}
	if t.HTML != nil {
		if h, err := htmltemplate.New("html").Option("missingkey=error").Parse(*t.HTML); err != nil {
			errs = append(errs, parseError("/html", "HTML", err))
		} else if tree := checkTree("/html", "HTML", h.Tree, len(h.Templates()), known); len(tree) > 0 {
			errs = append(errs, tree...)
		} else if err := dryRunHTML(h, t.Variables); err != nil {
			// The escaper of html/template runs at the first execute. A dry run
			// finds an escaper error now.
			errs = append(errs, FieldError{Field: "/html", Code: CodeInvalidValue, Message: "The HTML template has a syntax error that the escaper refuses."})
		}
	}
	return newViolation(CodeTemplateSyntaxInvalid, errs)
}

// parseError makes the field error of a parse error. The text has the line and
// no part of the source.
func parseError(ptr, name string, err error) FieldError {
	msg := "The " + name + " template has a syntax error."
	if m := linePattern.FindStringSubmatch(err.Error()); m != nil {
		msg = "The " + name + " template has a syntax error at line " + m[1] + "."
	}
	return FieldError{Field: ptr, Code: CodeInvalidValue, Message: msg}
}

func unknownVariable(name string) string {
	return "The " + name + " template uses a variable that is not in the list of variables."
}

// permittedFunctions are the functions that a template can call. They are the
// comparison functions, the logic functions, len, and the escape functions. The
// output of each of them is not larger than a small multiple of its input. The
// functions printf, print, println, index, slice, and call are not permitted.
// printf can make a very large output from a small template, and index and
// slice can read a value that is not in the list of variables.
var permittedFunctions = map[string]bool{
	"and": true, "or": true, "not": true,
	"eq": true, "ne": true, "lt": true, "le": true, "gt": true, "ge": true,
	"len": true, "html": true, "js": true, "urlquery": true,
}

func checkTree(ptr, name string, tree *parse.Tree, templateCount int, known map[string]bool) []FieldError {
	if templateCount > 1 {
		return []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: "The " + name + " template must not use the define or block action."}}
	}
	if tree == nil || tree.Root == nil {
		return nil
	}
	var errs []FieldError
	walk(tree.Root, func(n parse.Node) {
		switch n := n.(type) {
		case *parse.RangeNode, *parse.TemplateNode:
			errs = append(errs, FieldError{Field: ptr, Code: CodeInvalidValue, Message: "The " + name + " template must not use the range, template, define, or block action."})
		case *parse.FieldNode:
			if len(n.Ident) != 1 || !known[n.Ident[0]] {
				errs = append(errs, FieldError{Field: ptr, Code: CodeUnknown, Message: unknownVariable(name)})
			}
		case *parse.VariableNode:
			// $ is the data. $.Name is a field of the data. $x is a variable
			// that the template declares, and it has no field.
			if n.Ident[0] == "$" && len(n.Ident) == 2 {
				if !known[n.Ident[1]] {
					errs = append(errs, FieldError{Field: ptr, Code: CodeUnknown, Message: unknownVariable(name)})
				}
			} else if len(n.Ident) != 1 {
				errs = append(errs, FieldError{Field: ptr, Code: CodeUnknown, Message: unknownVariable(name)})
			}
		case *parse.IdentifierNode:
			if !permittedFunctions[n.Ident] {
				errs = append(errs, FieldError{Field: ptr, Code: CodeInvalidValue, Message: "The " + name + " template uses a function that is not permitted."})
			}
		}
	})
	return dedupe(errs)
}

func dedupe(errs []FieldError) []FieldError {
	seen := map[FieldError]bool{}
	out := make([]FieldError, 0, len(errs))
	for _, e := range errs {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

// walk calls f for each node of the tree.
func walk(n parse.Node, f func(parse.Node)) {
	if n == nil {
		return
	}
	f(n)
	switch n := n.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, c := range n.Nodes {
			walk(c, f)
		}
	case *parse.ActionNode:
		walkPipe(n.Pipe, f)
	case *parse.IfNode:
		walkBranch(n.Pipe, n.List, n.ElseList, f)
	case *parse.WithNode:
		walkBranch(n.Pipe, n.List, n.ElseList, f)
	case *parse.RangeNode:
		walkBranch(n.Pipe, n.List, n.ElseList, f)
	case *parse.TemplateNode:
		walkPipe(n.Pipe, f)
	case *parse.PipeNode:
		walkPipe(n, f)
	case *parse.CommandNode:
		for _, a := range n.Args {
			walk(a, f)
		}
	case *parse.ChainNode:
		walk(n.Node, f)
	}
}

func walkBranch(pipe *parse.PipeNode, list, elseList *parse.ListNode, f func(parse.Node)) {
	walkPipe(pipe, f)
	if list != nil {
		walk(list, f)
	}
	if elseList != nil {
		walk(elseList, f)
	}
}

func walkPipe(p *parse.PipeNode, f func(parse.Node)) {
	if p == nil {
		return
	}
	for _, c := range p.Cmds {
		walk(c, f)
	}
}

func dryRunHTML(h *htmltemplate.Template, vars []Variable) error {
	data := make(map[string]string, len(vars))
	for _, v := range vars {
		data[v.Name] = ""
	}
	clone, err := h.Clone()
	if err != nil {
		return err
	}
	if err := clone.Execute(&limitWriter{max: MaxBodyLength}, data); err != nil && strings.HasPrefix(err.Error(), "html/template:") {
		return err
	}
	return nil
}
