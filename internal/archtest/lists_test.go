package archtest_test

import (
	"os"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/techorionai/constellation-email/internal/archtest"
)

type depguardRule struct {
	ListMode string   `yaml:"list-mode"`
	Files    []string `yaml:"files"`
	Allow    []string `yaml:"allow"`
	Deny     []struct {
		Pkg string `yaml:"pkg"`
	} `yaml:"deny"`
}

func loadRules(t *testing.T) map[string]depguardRule {
	t.Helper()
	raw, err := os.ReadFile("../../.golangci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Linters struct {
			Settings struct {
				Depguard struct {
					Rules map[string]depguardRule `yaml:"rules"`
				} `yaml:"depguard"`
			} `yaml:"settings"`
		} `yaml:"linters"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Linters.Settings.Depguard.Rules
}

func sorted(in []string) []string {
	out := append([]string{}, in...)
	sort.Strings(out)
	return out
}

// U3: the lists in forbidden.go and allowed.go agree with .golangci.yml. Each
// forbidden prefix is in the deny list of each of the 4 layer rules. The allow
// lists of the domain, ports, and app rules agree with the lists of the layers.
func TestU3_ListsAgreeWithDepguard(t *testing.T) {
	rules := loadRules(t)
	for _, name := range []string{"domain", "ports", "app", "handlers"} {
		r, ok := rules[name]
		if !ok {
			t.Fatalf("the depguard rule %q is missing in .golangci.yml", name)
		}
		denied := map[string]bool{}
		for _, d := range r.Deny {
			denied[d.Pkg] = true
		}
		for _, f := range archtest.Forbidden {
			if !denied[f] {
				t.Errorf("the rule %q does not deny the forbidden prefix %q", name, f)
			}
		}
	}
	for _, l := range archtest.Layers {
		r := rules[l.Name]
		if r.ListMode != "strict" {
			t.Errorf("the rule %q must have list-mode strict, has %q", l.Name, r.ListMode)
		}
		want := []string{"$gostd"}
		for _, own := range l.Own {
			want = append(want, archtest.Module+"/"+own)
		}
		want = append(want, l.Modules...)
		if strings.Join(sorted(r.Allow), "\n") != strings.Join(sorted(want), "\n") {
			t.Errorf("the allow list of the rule %q is\n%v\nwant\n%v", l.Name, sorted(r.Allow), sorted(want))
		}
	}
	h := rules["handlers"]
	for _, own := range archtest.HandlersDeny {
		found := false
		for _, d := range h.Deny {
			found = found || d.Pkg == archtest.Module+"/"+own
		}
		if !found {
			t.Errorf("the handlers rule does not deny the own package %q", own)
		}
	}
}
