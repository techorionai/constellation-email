package archtest_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/archtest"
)

const root = "../.."

func fixtureRule(own ...string) archtest.Rule {
	return archtest.Rule{
		Dir: root, Module: archtest.Module, AllowList: true, Own: own, Forbidden: archtest.Forbidden,
	}
}

func mustCheck(t *testing.T, patterns []string, r archtest.Rule) []archtest.Violation {
	t.Helper()
	v, err := archtest.Check(patterns, r)
	if err != nil {
		t.Fatalf("the check must not give a load error: %v", err)
	}
	return v
}

// U1 (a): the 4 layer trees of the repository have no refused import.
func TestU1a_RepositoryLayers(t *testing.T) {
	for _, l := range archtest.Layers {
		if v := mustCheck(t, l.Patterns, archtest.LayerRule(root, l)); len(v) > 0 {
			t.Errorf("layer %s: %v", l.Name, v)
		}
	}
	if v := mustCheck(t, archtest.HandlersPatterns, archtest.HandlersRule(root)); len(v) > 0 {
		t.Errorf("handlers: %v", v)
	}
}

// U1 (b): a fixture domain package that imports net/smtp fails. The failure
// names the package and net/smtp.
func TestU1b_DomainImportsSMTP(t *testing.T) {
	const pkg = archtest.Module + "/internal/archtest/testdata/smtpdomain"
	v := mustCheck(t, []string{"./internal/archtest/testdata/smtpdomain"}, fixtureRule("internal/archtest/testdata"))
	if len(v) != 1 || v[0].Dependency != "net/smtp" || v[0].Package != pkg {
		t.Fatalf("violations = %+v", v)
	}
	if msg := v[0].String(); !strings.Contains(msg, pkg) || !strings.Contains(msg, "net/smtp") {
		t.Fatalf("the message does not name the package and the dependency: %s", msg)
	}
}

// U1 (c): a fixture port that imports a helper that imports net/smtp fails. The
// failure names the indirect import chain.
func TestU1c_IndirectImport(t *testing.T) {
	v := mustCheck(t, []string{"./internal/archtest/testdata/indirectport"}, fixtureRule("internal/archtest/testdata"))
	if len(v) != 1 || v[0].Dependency != "net/smtp" {
		t.Fatalf("violations = %+v", v)
	}
	want := []string{
		archtest.Module + "/internal/archtest/testdata/indirectport",
		archtest.Module + "/internal/archtest/testdata/helper",
		"net/smtp",
	}
	if strings.Join(v[0].Chain, ",") != strings.Join(want, ",") {
		t.Fatalf("chain = %v, want %v", v[0].Chain, want)
	}
}

func nestedRule() archtest.Rule {
	return archtest.Rule{Dir: "testdata/nested", Module: "example.test/nested", AllowList: true, Own: []string{"port"}}
}

// U1 (d): a fixture port imports a module that is not on the allow list. The
// module is a nested module with a replace to a local fake module, so the load
// works with no network.
func TestU1d_ModuleNotOnAllowList(t *testing.T) {
	v := mustCheck(t, []string{"./port"}, nestedRule())
	if len(v) != 1 || v[0].Dependency != "example.test/fakesdk" || !strings.Contains(v[0].Reason, "not on the allow list") {
		t.Fatalf("violations = %+v", v)
	}
	// The same rule with the module on the allow list passes.
	r := nestedRule()
	r.Modules = []string{"example.test/fakesdk"}
	if v := mustCheck(t, []string{"./port"}, r); len(v) != 0 {
		t.Fatalf("violations = %+v", v)
	}
}

// U1 (e): the same nested module with the forbidden prefix and the handlers
// rule fails. The failure names the forbidden prefix.
func TestU1e_ForbiddenPrefix(t *testing.T) {
	r := archtest.Rule{Dir: "testdata/nested", Module: "example.test/nested", Forbidden: []string{"example.test/fakesdk"}}
	v := mustCheck(t, []string{"./port"}, r)
	if len(v) != 1 || !strings.Contains(v[0].Reason, `forbidden prefix "example.test/fakesdk"`) {
		t.Fatalf("violations = %+v", v)
	}
}

// The handlers rule refuses an own adapter package. The helper fixture stands in
// for the adapter.
func TestHandlersDenyOwn(t *testing.T) {
	r := archtest.Rule{Dir: root, Module: archtest.Module, DenyOwn: []string{"internal/archtest/testdata/helper"}}
	v := mustCheck(t, []string{"./internal/archtest/testdata/indirectport"}, r)
	if len(v) != 1 || !strings.Contains(v[0].Reason, "must not import this own package") {
		t.Fatalf("violations = %+v", v)
	}
}

// R1: the domain and the ports have no transitive modules. A fixture domain
// package that imports a golang.org/x module fails with the rule of the real
// domain layer, except for the own package path of the fixture.
func TestU1f_DomainAndPortsHaveNoTransitiveModules(t *testing.T) {
	for _, l := range []archtest.Layer{archtest.Domain, archtest.Ports} {
		if len(l.Transitive) != 0 || len(l.Modules) != 0 {
			t.Errorf("layer %s must have no modules: %v %v", l.Name, l.Modules, l.Transitive)
		}
		r := archtest.LayerRule(root, l)
		r.Own = append(r.Own, "internal/archtest/testdata")
		v := mustCheck(t, []string{"./internal/archtest/testdata/xdomain"}, r)
		if len(v) == 0 || !strings.Contains(v[0].Reason, "not on the allow list") || !strings.HasPrefix(v[0].Dependency, "golang.org/x/") {
			t.Errorf("layer %s: violations = %+v", l.Name, v)
		}
	}
	// The app layer allows the modules that its dependencies use.
	if len(archtest.App.Transitive) == 0 {
		t.Error("the app layer must list its transitive modules")
	}
}

// U15: the new ports and adapters. An application layer file that imports the
// SMTP adapter, a domain file that imports a port, and a port file that imports
// platform-go each fail. The real layers pass (U1 a).
func TestU15_NewPortsAndAdapters(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, dep string
		layer              archtest.Layer
	}{
		{"an app file that imports the SMTP adapter", "appsmtp", archtest.Module + "/internal/adapters/smtp", archtest.App},
		{"a domain file that imports a port", "domainport", archtest.Module + "/internal/ports/mailsender", archtest.Domain},
		{"a port file that imports platform-go", "portplatform", "github.com/techorionai/constellation-platform-go/clients/valkey", archtest.Ports},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := archtest.LayerRule(root, tc.layer)
			r.Own = append(append([]string{}, r.Own...), "internal/archtest/testdata")
			// The domain layer must not see the ports, also if the fixture
			// directory is on the list of the own packages.
			v := mustCheck(t, []string{"./internal/archtest/testdata/" + tc.pattern}, r)
			found := false
			for _, x := range v {
				found = found || x.Dependency == tc.dep
			}
			if !found {
				t.Fatalf("no violation for %s: %+v", tc.dep, v)
			}
		})
	}
}

// R1: the handlers rule has an allow list. A handler that imports a module that
// is not on the list fails, also if the module is not a known provider SDK and
// not in the forbidden list. The nested fixture module stands in for the SDK.
func TestR1_HandlersAllowList(t *testing.T) {
	r := archtest.HandlersRule(root)
	if !r.AllowList {
		t.Fatal("the handlers rule must have an allow list")
	}
	nested := archtest.Rule{
		Dir: "testdata/nested", Module: "example.test/nested", AllowList: true, Own: []string{"port"},
		Modules: r.Modules, Transitive: r.Transitive, Forbidden: r.Forbidden,
	}
	v := mustCheck(t, []string{"./port"}, nested)
	if len(v) != 1 || v[0].Dependency != "example.test/fakesdk" || !strings.Contains(v[0].Reason, "not on the allow list") {
		t.Fatalf("violations = %+v", v)
	}
	// The handlers rule also refuses the own adapters and the composition root,
	// because they are not in the list of the own packages.
	for _, own := range []string{"internal/adapters/smtp", "internal/services"} {
		for _, allowed := range r.Own {
			if own == allowed || strings.HasPrefix(own, allowed+"/") {
				t.Errorf("the handlers rule allows %s", own)
			}
		}
	}
}
