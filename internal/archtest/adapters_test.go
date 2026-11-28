package archtest_test

import (
	"strings"
	"testing"

	"github.com/techorionai/constellation-email/internal/archtest"
)

// U12: the import test with the new code. The 4 core layers pass (U1 a). A port
// that imports an AWS SDK package, an app file that imports an AWS SDK package,
// and a handler that imports the SNS adapter each fail. A non-test file that
// calls a test-only option of an adapter fails. The core allow lists have no
// AWS module.
func TestU12_ProviderCodeIsOnlyInAdapters(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, dep string
		layer              archtest.Layer
	}{
		{"a port that imports the SES SDK", "portaws", "github.com/aws/aws-sdk-go-v2/service/sesv2", archtest.Ports},
		{"an app file that imports an AWS SDK package", "appaws", "github.com/aws/aws-sdk-go-v2/aws", archtest.App},
		{"a handler that imports the SNS adapter", "handleradapter", archtest.Module + "/internal/adapters/sns", archtest.Handlers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := archtest.LayerRule(root, tc.layer)
			r.Own = append(append([]string{}, r.Own...), "internal/archtest/testdata")
			if tc.layer.Name == "handlers" {
				// The fixture directory is in the list of the own packages, but the
				// adapters are not.
				r.Own = append(r.Own, "internal/archtest/testdata")
			}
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

	t.Run("no AWS module in a core allow list", func(t *testing.T) {
		for _, l := range archtest.Layers {
			for _, m := range append(append([]string{}, l.Modules...), l.Transitive...) {
				if strings.HasPrefix(m, "github.com/aws/") {
					t.Errorf("layer %s allows %s", l.Name, m)
				}
			}
		}
	})

	t.Run("a non-test file that calls a test option", func(t *testing.T) {
		v, err := archtest.CheckTestOnly("testdata/testonly", archtest.TestOnlyFunctions)
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 2 {
			t.Fatalf("violations = %+v, want 2 (the file bad/call.go calls both options)", v)
		}
		for _, x := range v {
			if x.File != "bad/call.go" {
				t.Errorf("violation in %s, want only bad/call.go", x.File)
			}
		}
	})

	t.Run("the repository has no production caller of a test option", func(t *testing.T) {
		v, err := archtest.CheckTestOnly(root, archtest.TestOnlyFunctions)
		if err != nil {
			t.Fatal(err)
		}
		if len(v) != 0 {
			t.Errorf("production code calls a test-only option: %+v", v)
		}
	})
}
