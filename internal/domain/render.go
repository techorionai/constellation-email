package domain

import (
	"bytes"
	"errors"
	htmltemplate "html/template"
	"sort"
	"strings"
	"text/template"
	"unicode/utf8"
)

// Rendered is the result of a template render.
type Rendered struct {
	Subject string
	Text    string
	// HTML is nil when the template has no HTML part.
	HTML *string
}

var errTooLarge = errors.New("the output is too large")

// limitWriter writes into a buffer and fails when the output is larger than
// max. It counts bytes, or characters when runes is true.
type limitWriter struct {
	buf   bytes.Buffer
	max   int
	runes bool
	n     int
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.runes {
		w.n += utf8.RuneCount(p)
	} else {
		w.n += len(p)
	}
	if w.n > w.max {
		return 0, errTooLarge
	}
	return w.buf.Write(p)
}

// RenderTemplate renders the 3 parts of a template. It adds an empty string for
// each optional variable that vars does not have. It returns an error with the
// code template_variables_invalid for a required variable that is missing, a
// variable that is not in the list, a part that is larger than its limit (998
// characters for the subject, 1 MiB for the text and for the HTML), and a part
// that the render cannot finish. The render stops at the limit. It returns an
// error with the code validation_failed if the rendered subject is not a valid
// header value (CheckHeaderValue). The errors have no value of the request.
func RenderTemplate(t Template, vars map[string]string) (Rendered, *Violation) {
	data := make(map[string]string, len(t.Variables))
	listed := make(map[string]bool, len(t.Variables))
	var errs []FieldError
	for _, v := range t.Variables {
		listed[v.Name] = true
		val, ok := vars[v.Name]
		switch {
		case ok:
			data[v.Name] = val
		case v.Required:
			errs = append(errs, FieldError{Field: "/template/variables/" + pointerSegment(v.Name), Code: CodeRequired, Message: "The variable " + v.Name + " is required."})
		default:
			data[v.Name] = ""
		}
	}
	names := make([]string, 0, len(vars))
	for name := range vars {
		if !listed[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		errs = append(errs, FieldError{Field: "/template/variables/" + pointerSegment(name), Code: CodeUnknown, Message: "The template has no variable with this name."})
	}
	if v := newViolation(CodeTemplateVariablesInvalid, errs); v != nil {
		return Rendered{}, v
	}

	var out Rendered
	var err error
	if out.Subject, err = renderText("subject", t.Subject, data, MaxHeaderLength, true); err != nil {
		return Rendered{}, renderViolation("/subject", "subject", err)
	}
	if out.Text, err = renderText("text", t.Text, data, MaxBodyLength, false); err != nil {
		return Rendered{}, renderViolation("/text", "text", err)
	}
	if t.HTML != nil {
		html, err := renderHTML(*t.HTML, data)
		if err != nil {
			return Rendered{}, renderViolation("/html", "HTML", err)
		}
		out.HTML = &html
	}
	if err := CheckHeaderValue(out.Subject); err != nil {
		return Rendered{}, &Violation{Code: CodeValidationFailed, Fields: []FieldError{{
			Field: "/subject", Code: CodeInvalidValue, Message: "The rendered subject must have 1 to 998 characters and no control character.",
		}}}
	}
	return out, nil
}

// maxPointerName is the largest number of bytes of a caller variable name that
// a field pointer shows.
const maxPointerName = 64

// pointerSegment makes one segment of a JSON Pointer (RFC 6901) from a name
// that the caller sends. It cuts the name to maxPointerName bytes at a rune
// boundary, then escapes "~" as "~0" and "/" as "~1". The cut goes first, so
// the escapes stay whole. The error text does not repeat the name.
func pointerSegment(name string) string {
	if len(name) > maxPointerName {
		cut := maxPointerName
		for cut > 0 && !utf8.RuneStart(name[cut]) {
			cut--
		}
		name = name[:cut]
	}
	name = strings.ReplaceAll(name, "~", "~0")
	return strings.ReplaceAll(name, "/", "~1")
}

func renderViolation(ptr, name string, err error) *Violation {
	msg := "The " + name + " part cannot be rendered with these variables."
	if errors.Is(err, errTooLarge) {
		msg = "The " + name + " part is larger than its limit."
	}
	return &Violation{Code: CodeTemplateVariablesInvalid, Fields: []FieldError{{Field: ptr, Code: CodeInvalidValue, Message: msg}}}
}

func renderText(name, src string, data map[string]string, limit int, runes bool) (string, error) {
	t, err := template.New(name).Option("missingkey=error").Parse(src)
	if err != nil {
		return "", err
	}
	w := &limitWriter{max: limit, runes: runes}
	if err := t.Execute(w, data); err != nil {
		return "", err
	}
	return w.buf.String(), nil
}

func renderHTML(src string, data map[string]string) (string, error) {
	t, err := htmltemplate.New("html").Option("missingkey=error").Parse(src)
	if err != nil {
		return "", err
	}
	w := &limitWriter{max: MaxBodyLength}
	if err := t.Execute(w, data); err != nil {
		return "", err
	}
	return w.buf.String(), nil
}
