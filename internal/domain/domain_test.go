package domain_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/domain"
)

func str(s string) *string { return &s }

func validInput() domain.NewTemplateInput {
	return domain.NewTemplateInput{
		Key: "welcome", Subject: "Hello {{.Name}}", Text: "Hi {{.Name}}, {{.Note}}", HTML: str("<p>Hi {{.Name}}</p>"),
		Variables: []domain.Variable{{Name: "Name", Required: true}, {Name: "Note"}},
	}
}

func hasField(v *domain.Violation, field string) bool {
	if v == nil {
		return false
	}
	for _, f := range v.Fields {
		if f.Field == field {
			return true
		}
	}
	return false
}

// U8: template parse cases.
func TestU8_TemplateParse(t *testing.T) {
	if v := validInput().Validate(); v != nil {
		t.Fatalf("a valid template: %v", v)
	}
	syntax := map[string]func(*domain.NewTemplateInput){
		"unterminated action":     func(in *domain.NewTemplateInput) { in.Text = "{{.Name" },
		"variable not in list":    func(in *domain.NewTemplateInput) { in.Text = "{{.Other}}" },
		"function not standard":   func(in *domain.NewTemplateInput) { in.Text = "{{shout .Name}}" },
		"range action":            func(in *domain.NewTemplateInput) { in.Text = "{{range 100}}x{{end}}" },
		"define and template":     func(in *domain.NewTemplateInput) { in.Text = `{{define "a"}}{{template "a"}}{{end}}` },
		"block action":            func(in *domain.NewTemplateInput) { in.Text = `{{block "a" .}}x{{end}}` },
		"variable in the subject": func(in *domain.NewTemplateInput) { in.Subject = "{{.Other}}" },
		"error in the html":       func(in *domain.NewTemplateInput) { in.HTML = str("<p>{{.Name</p>") },
		// R6: printf makes a very large output from a small template.
		"printf in the text":    func(in *domain.NewTemplateInput) { in.Text = `{{printf "%0999999s" ""}}` },
		"printf in the html":    func(in *domain.NewTemplateInput) { in.HTML = str(`<p>{{printf "%0999999s" ""}}</p>`) },
		"printf in the subject": func(in *domain.NewTemplateInput) { in.Subject = `{{printf "%0999999s" ""}}` },
		"print in the text":     func(in *domain.NewTemplateInput) { in.Text = `{{print .Name}}` },
		"println in the text":   func(in *domain.NewTemplateInput) { in.Text = `{{println .Name}}` },
		"printf after a pipe":   func(in *domain.NewTemplateInput) { in.Text = `{{.Name | printf "%0999999s"}}` },
		"printf in an if":       func(in *domain.NewTemplateInput) { in.Text = `{{if printf "%0999999s" ""}}x{{end}}` },
		// R8: a variable node and the index function.
		"dollar variable unknown": func(in *domain.NewTemplateInput) { in.Text = "{{$.unknown}}" },
		"dollar variable deep":    func(in *domain.NewTemplateInput) { in.Text = "{{$.Name.x}}" },
		"index on dot":            func(in *domain.NewTemplateInput) { in.Text = `{{index . "x"}}` },
		"slice function":          func(in *domain.NewTemplateInput) { in.Text = `{{slice .Name 1}}` },
		"call function":           func(in *domain.NewTemplateInput) { in.Text = `{{call .Name}}` },
	}
	for name, change := range syntax {
		in := validInput()
		change(&in)
		v := in.Validate()
		if v == nil || v.Code != domain.CodeTemplateSyntaxInvalid || len(v.Fields) == 0 {
			t.Errorf("%s: violation = %+v, want template_syntax_invalid with a field", name, v)
		}
	}
	// The permitted functions and the known dollar variable are valid.
	for _, ok := range []string{`{{$.Name}}`, `{{if eq .Name "a"}}x{{end}}`, `{{len .Name}}`, `{{html .Name}}`, `{{$x := .Name}}{{$x}}`} {
		in := validInput()
		in.Text = ok
		if v := in.Validate(); v != nil {
			t.Errorf("%s must be valid: %+v", ok, v)
		}
	}
	// The error has the line and no part of the source.
	in := validInput()
	in.Text = "line one\n{{.Name"
	v := in.Validate()
	if v == nil || !strings.Contains(v.Fields[0].Message, "line 2") || strings.Contains(v.Fields[0].Message, "line one") {
		t.Errorf("the message must name the line and no source: %+v", v)
	}

	key := func(k string) *domain.Violation {
		in := validInput()
		in.Key = k
		return in.Validate()
	}
	if v := key(strings.Repeat("a", 64)); v != nil {
		t.Errorf("a key of 64 characters: %v", v)
	}
	for _, k := range []string{strings.Repeat("a", 65), "Bad", "", "1abc"} {
		if v := key(k); v == nil || v.Code != domain.CodeValidationFailed || !hasField(v, "/key") {
			t.Errorf("key %q: violation = %+v", k, v)
		}
	}
	in = validInput()
	in.Variables = append(in.Variables, domain.Variable{Name: "1x"})
	if v := in.Validate(); v == nil || v.Code != domain.CodeValidationFailed {
		t.Errorf("a variable name 1x: violation = %+v", v)
	}
}

func renderTemplate() domain.Template {
	return domain.Template{
		Key: "t", Subject: "Hello {{.Name}}", Text: "Hi {{.Name}}. {{.Note}}", HTML: str("<p>{{.Name}}</p>"),
		Variables: []domain.Variable{{Name: "Name", Required: true}, {Name: "Note"}},
	}
}

// U9: template render cases.
func TestU9_TemplateRender(t *testing.T) {
	tpl := renderTemplate()
	out, v := domain.RenderTemplate(tpl, map[string]string{"Name": "Ann", "Note": "ok"})
	if v != nil || out.Subject != "Hello Ann" || out.Text != "Hi Ann. ok" || out.HTML == nil || *out.HTML != "<p>Ann</p>" {
		t.Fatalf("render = %+v, %v", out, v)
	}

	if _, v := domain.RenderTemplate(tpl, map[string]string{}); v == nil || v.Code != domain.CodeTemplateVariablesInvalid || !hasField(v, "/template/variables/Name") {
		t.Errorf("a missing required variable: %+v", v)
	}
	if _, v := domain.RenderTemplate(tpl, map[string]string{"Name": "Ann", "Other": "x"}); v == nil || v.Code != domain.CodeTemplateVariablesInvalid || !hasField(v, "/template/variables/Other") {
		t.Errorf("an unknown variable: %+v", v)
	}

	// The HTML part escapes the value. The text part keeps it as given.
	out, v = domain.RenderTemplate(tpl, map[string]string{"Name": "<script>", "Note": "<script>"})
	if v != nil || !strings.Contains(*out.HTML, "&lt;script&gt;") || !strings.Contains(out.Text, "<script>") {
		t.Errorf("escape: %+v, %v", out, v)
	}

	// An optional variable with no value gives an empty string.
	out, v = domain.RenderTemplate(tpl, map[string]string{"Name": "Ann"})
	if v != nil || out.Text != "Hi Ann. " {
		t.Errorf("optional variable: %q, %v", out.Text, v)
	}

	// A text output of more than 1 MiB. The render stops at the limit.
	big := domain.Template{
		Key: "big", Subject: "s", Text: strings.Repeat("{{.V}}", 200), Variables: []domain.Variable{{Name: "V", Required: true}},
	}
	if _, v := domain.RenderTemplate(big, map[string]string{"V": strings.Repeat("x", 10000)}); v == nil || v.Code != domain.CodeTemplateVariablesInvalid || !hasField(v, "/text") {
		t.Errorf("a large text: %+v", v)
	}
	// A subject output of more than 998 characters.
	long := domain.Template{Key: "long", Subject: "{{.V}}", Text: "t", Variables: []domain.Variable{{Name: "V", Required: true}}}
	if _, v := domain.RenderTemplate(long, map[string]string{"V": strings.Repeat("x", 999)}); v == nil || v.Code != domain.CodeTemplateVariablesInvalid || !hasField(v, "/subject") {
		t.Errorf("a long subject: %+v", v)
	}
	if _, v := domain.RenderTemplate(long, map[string]string{"V": strings.Repeat("x", 998)}); v != nil {
		t.Errorf("a subject of 998 characters: %+v", v)
	}

	// CR and LF in the rendered subject. The same value in the text part is kept.
	inj := "x\r\nBcc: a@b.example"
	sub := domain.Template{Key: "sub", Subject: "Re {{.V}}", Text: "t", Variables: []domain.Variable{{Name: "V", Required: true}}}
	if _, v := domain.RenderTemplate(sub, map[string]string{"V": inj}); v == nil || v.Code != domain.CodeValidationFailed || !hasField(v, "/subject") {
		t.Errorf("a subject with CR and LF: %+v", v)
	}
	txt := domain.Template{Key: "txt", Subject: "s", Text: "{{.V}}", Variables: []domain.Variable{{Name: "V", Required: true}}}
	out, v = domain.RenderTemplate(txt, map[string]string{"V": inj})
	if v != nil || out.Text != inj {
		t.Errorf("the text part must keep the value: %q, %v", out.Text, v)
	}
	// No violation message has a value of the request.
	if _, v := domain.RenderTemplate(sub, map[string]string{"V": inj}); strings.Contains(v.Fields[0].Message, "Bcc") {
		t.Errorf("the message has a value: %q", v.Fields[0].Message)
	}
}

// U10: sender match.
func TestU10_SenderMatch(t *testing.T) {
	domainRule := []domain.SenderRule{{Kind: domain.KindDomain, Value: "example.com"}}
	for from, want := range map[string]bool{
		"a@example.com": true, "a@EXAMPLE.Com": true, "a@sub.example.com": false,
		"a@example.com.evil.test": false, "a@evilexample.com": false, "example.com": false,
	} {
		if got := domain.SenderAllowed(domainRule, from); got != want {
			t.Errorf("rule example.com, from %q = %v, want %v", from, got, want)
		}
	}
	addressRule := []domain.SenderRule{{Kind: domain.KindAddress, Value: "a@example.com"}}
	for from, want := range map[string]bool{"A@Example.com": true, "b@example.com": false, "a@sub.example.com": false} {
		if got := domain.SenderAllowed(addressRule, from); got != want {
			t.Errorf("rule a@example.com, from %q = %v, want %v", from, got, want)
		}
	}
	if domain.SenderAllowed(nil, "a@example.com") {
		t.Error("no rule must not allow a sender")
	}
}

// U11: address check.
func TestU11_AddressCheck(t *testing.T) {
	long254 := strings.Repeat("a", 242) + "@example.com"
	if len(long254) != 254 {
		t.Fatalf("test data: length %d", len(long254))
	}
	for _, v := range []string{"a@example.com", long254} {
		if errs := domain.CheckAddress("/address", v); len(errs) != 0 {
			t.Errorf("address %q: %v", v, errs)
		}
	}
	for _, v := range []string{
		`"A" <a@b.example>`, long254 + "a", "not-an-address", "a@example.com\n", "a b@example.com", "",
	} {
		errs := domain.CheckAddress("/address", v)
		if len(errs) != 1 {
			t.Errorf("address %q: %v", v, errs)
			continue
		}
		if v != "" && strings.Contains(errs[0].Message, strings.TrimSpace(v)) {
			t.Errorf("the message has the value: %q", errs[0].Message)
		}
	}
}

// U15: sender rule value check.
func TestU15_SenderRuleValue(t *testing.T) {
	ok := map[string]struct{ kind, in, want string }{
		"domain":      {domain.KindDomain, "example.com", "example.com"},
		"domain case": {domain.KindDomain, "Example.COM", "example.com"},
		"idna":        {domain.KindDomain, "xn--bcher-kva.example", "xn--bcher-kva.example"},
		"address":     {domain.KindAddress, "A@Example.com", "a@example.com"},
	}
	for name, tc := range ok {
		got, v := domain.NewSenderRuleInput{App: "helpdesk", Kind: tc.kind, Value: tc.in}.Validate()
		if v != nil || got.Value != tc.want {
			t.Errorf("%s: value = %q, violation = %v", name, got.Value, v)
		}
	}
	bad := map[string]struct{ kind, in string }{
		"unicode domain":       {domain.KindDomain, "bücher.example"},
		"display name":         {domain.KindAddress, `"A" <a@example.com>`},
		"domain kind, address": {domain.KindDomain, "a@example.com"},
		"address kind, domain": {domain.KindAddress, "example.com"},
		"two characters":       {domain.KindDomain, "ab"},
		"unicode address":      {domain.KindAddress, "a@bücher.example"},
		"unknown kind":         {"other", "example.com"},
		"one label":            {domain.KindDomain, "localhost"},
		"hyphen at the start":  {domain.KindDomain, "-a.example"},
	}
	for name, tc := range bad {
		_, v := domain.NewSenderRuleInput{App: "helpdesk", Kind: tc.kind, Value: tc.in}.Validate()
		if v == nil || v.Code != domain.CodeValidationFailed {
			t.Errorf("%s: violation = %v", name, v)
			continue
		}
		for _, f := range v.Fields {
			if strings.Contains(f.Message, tc.in) {
				t.Errorf("%s: the message has the value", name)
			}
		}
	}
	if _, v := (domain.NewSenderRuleInput{App: "Bad App", Kind: domain.KindDomain, Value: "example.com"}).Validate(); !hasField(v, "/app") {
		t.Errorf("a bad app key: %v", v)
	}
}

// U16: domain.CheckHeaderValue and the template limits.
func TestU16_HeaderValue(t *testing.T) {
	for _, s := range []string{"a", strings.Repeat("a", 998), "bücher", strings.Repeat("ü", 998)} {
		if err := domain.CheckHeaderValue(s); err != nil {
			t.Errorf("%.20q: %v", s, err)
		}
	}
	for name, s := range map[string]string{
		"empty": "", "999 characters": strings.Repeat("a", 999), "LF": "a\nb", "CR": "a\rb", "NUL": "a\x00b",
		"U+001F": "a\x1fb", "U+007F": "a\x7fb", "tab": "a\tb", "invalid UTF-8": "a\xffb",
	} {
		if err := domain.CheckHeaderValue(s); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "a\nb") {
			t.Errorf("%s: the error has the value", name)
		}
	}
}

func TestU16_TemplateLimits(t *testing.T) {
	in := validInput()
	in.Subject = "a\nBcc: x@y.example"
	if v := in.Validate(); v == nil || v.Code != domain.CodeValidationFailed || !hasField(v, "/subject") {
		t.Errorf("a subject with LF on create: %+v", v)
	}
	// An update with the same subject on an existing template.
	current := domain.Template{Key: "k", Subject: "s", Text: "t"}
	up := domain.UpdateTemplateInput{Subject: str("a\r\nBcc: x@y.example")}
	if v := up.Validate(current); v == nil || v.Code != domain.CodeValidationFailed || !hasField(v, "/subject") {
		t.Errorf("a subject with CR and LF on update: %+v", v)
	}

	in = validInput()
	for i := 0; i < 51; i++ {
		in.Variables = append(in.Variables, domain.Variable{Name: "V" + strings.Repeat("a", i+1)})
	}
	if v := in.Validate(); v == nil || !hasField(v, "/variables") {
		t.Errorf("51 variables: %+v", v)
	}
	in = validInput()
	in.Description = str(strings.Repeat("d", 501))
	if v := in.Validate(); v == nil || !hasField(v, "/description") {
		t.Errorf("a description of 501 characters: %+v", v)
	}
	in = validInput()
	in.Text = ""
	if v := in.Validate(); v == nil || v.Code != domain.CodeValidationFailed || !hasField(v, "/text") {
		t.Errorf("an empty text: %+v", v)
	}
	in = validInput()
	in.HTML = str("")
	if v := in.Validate(); v == nil || !hasField(v, "/html") {
		t.Errorf("an empty HTML on create: %+v", v)
	}
	in = validInput()
	in.Variables = append(in.Variables, domain.Variable{Name: "Name"})
	if v := in.Validate(); v == nil || v.Code != domain.CodeValidationFailed {
		t.Errorf("a duplicate variable: %+v", v)
	}
}

func TestUpdateApplyAndChangedFields(t *testing.T) {
	current := domain.Template{Key: "k", Subject: "s", Text: "t", HTML: str("<p>x</p>"), Description: str("d")}
	// An empty string for HTML removes the HTML part.
	u := domain.UpdateTemplateInput{HTML: str("")}
	if got := current.Apply(u); got.HTML != nil {
		t.Errorf("html = %v, want nil", got.HTML)
	}
	if got := domain.ChangedFields(current, u); strings.Join(got, ",") != domain.FieldHTML {
		t.Errorf("changed fields = %v", got)
	}
	// The same values change nothing.
	same := domain.UpdateTemplateInput{Subject: str("s"), Text: str("t"), HTML: str("<p>x</p>"), Description: str("d")}
	if got := domain.ChangedFields(current, same); len(got) != 0 {
		t.Errorf("changed fields = %v", got)
	}
	vars := []domain.Variable{{Name: "A"}}
	all := domain.UpdateTemplateInput{Subject: str("s2"), Text: str("t2"), Description: str(""), Variables: &vars}
	if got := domain.ChangedFields(current, all); strings.Join(got, ",") != "description,subject,text,variables" {
		t.Errorf("changed fields = %v", got)
	}
	if !(domain.UpdateTemplateInput{}).Empty() || u.Empty() {
		t.Error("Empty is wrong")
	}
}

func TestSuppression(t *testing.T) {
	if v := (domain.NewSuppressionInput{Address: "a@example.com"}).Validate(); v != nil {
		t.Errorf("a valid address: %v", v)
	}
	if v := (domain.NewSuppressionInput{Address: "no"}).Validate(); v == nil || v.Code != domain.CodeValidationFailed {
		t.Errorf("an invalid address: %v", v)
	}
	if domain.AddressKey("A@Example.COM") != "a@example.com" {
		t.Error("the address key must be in lower case")
	}
	if !domain.ValidReason("bounce") || domain.ValidReason("x") {
		t.Error("ValidReason is wrong")
	}
}

// R12: the field pointer of an unknown variable escapes "~" and "/" (RFC 6901),
// cuts a long name, and the message does not repeat the name of the caller.
func TestR12_UnknownVariablePointerIsEscaped(t *testing.T) {
	tpl := renderTemplate()
	long := strings.Repeat("é", 100)
	vars := map[string]string{"Name": "Ann", "a/b~c": "x", long: "y"}
	_, v := domain.RenderTemplate(tpl, vars)
	if v == nil || v.Code != domain.CodeTemplateVariablesInvalid {
		t.Fatalf("violation = %+v", v)
	}
	if !hasField(v, "/template/variables/a~1b~0c") {
		t.Errorf("the escaped pointer is missing: %+v", v.Fields)
	}
	for _, f := range v.Fields {
		if strings.Contains(f.Field[len("/template/variables/"):], "/") || strings.Contains(f.Message, "a/b") {
			t.Errorf("an unescaped segment or an echoed name: %+v", f)
		}
		if len(f.Field) > len("/template/variables/")+64 {
			t.Errorf("the pointer is not cut: %d bytes", len(f.Field))
		}
		if strings.Contains(f.Message, "é") {
			t.Errorf("the message has the name: %q", f.Message)
		}
	}
}
