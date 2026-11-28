package archtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"sort"
	"strings"
)

// Rule is the import rule for a set of packages.
type Rule struct {
	// Dir is the directory where go list runs. It is in the module of the
	// packages. An empty value is the current directory.
	Dir string
	// Module is the module path of the packages. A dependency in this module is
	// an own package.
	Module string
	// AllowList selects the mode. If it is true, a dependency must be in the
	// standard library, an own package in Own, or a module in Modules or
	// Transitive. If it is false, the check refuses only the dependencies that
	// match Forbidden and the own packages in DenyOwn.
	AllowList  bool
	Own        []string
	Modules    []string
	Transitive []string
	DenyOwn    []string
	// Forbidden are the import path prefixes that no dependency can match, also
	// in the standard library.
	Forbidden []string
}

// Violation is one dependency that the rule refuses.
type Violation struct {
	// Package is the package of the layer that has the dependency, directly or
	// indirectly.
	Package string
	// Dependency is the import path of the refused dependency.
	Dependency string
	// Reason says which rule the dependency breaks.
	Reason string
	// Chain is the import chain from Package to Dependency.
	Chain []string
}

// String returns the failure message. It names the package, the dependency, and
// the import chain, and it tells a person what to do.
func (v Violation) String() string {
	return fmt.Sprintf("package %s depends on %s: %s. Import chain: %s. "+
		"Only internal/adapters/<provider>/ and internal/services/ can import a provider SDK or a mail library. "+
		"Add a module to internal/archtest/allowed.go only if it is not a provider SDK and not a mail library.",
		v.Package, v.Dependency, v.Reason, strings.Join(v.Chain, " -> "))
}

type listedPackage struct {
	ImportPath string
	Standard   bool
	DepOnly    bool
	Imports    []string
	Module     *struct{ Path string }
	Error      *struct{ Err string }
}

// Check runs go list -deps for the patterns and compares each dependency, also
// an indirect dependency, with the rule. It returns an error if go list cannot
// load a package. A load error is no import failure.
func Check(patterns []string, r Rule) ([]Violation, error) {
	pkgs, err := list(r.Dir, patterns)
	if err != nil {
		return nil, err
	}
	byPath := make(map[string]*listedPackage, len(pkgs))
	for i := range pkgs {
		byPath[pkgs[i].ImportPath] = &pkgs[i]
	}
	// parent gives the first importer on a shortest path from a root package.
	parent := map[string]string{}
	var queue []string
	for _, p := range pkgs {
		if !p.DepOnly {
			parent[p.ImportPath] = ""
			queue = append(queue, p.ImportPath)
		}
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, imp := range byPath[cur].Imports {
			if _, seen := parent[imp]; !seen && byPath[imp] != nil {
				parent[imp] = cur
				queue = append(queue, imp)
			}
		}
	}
	var out []Violation
	for _, p := range pkgs {
		reason := refuse(p, r)
		if reason == "" {
			continue
		}
		chain := []string{p.ImportPath}
		for at := parent[p.ImportPath]; at != ""; at = parent[at] {
			chain = append([]string{at}, chain...)
		}
		out = append(out, Violation{Package: chain[0], Dependency: p.ImportPath, Reason: reason, Chain: chain})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dependency < out[j].Dependency })
	return out, nil
}

// refuse returns the reason why the rule refuses the package, or an empty text.
func refuse(p listedPackage, r Rule) string {
	for _, f := range r.Forbidden {
		if strings.HasPrefix(p.ImportPath, f) {
			return fmt.Sprintf("the import path matches the forbidden prefix %q", f)
		}
	}
	if p.Standard {
		return ""
	}
	module := ""
	if p.Module != nil {
		module = p.Module.Path
	}
	if module == r.Module {
		rel := strings.TrimPrefix(p.ImportPath, r.Module+"/")
		if r.AllowList {
			if !hasPathPrefix(rel, r.Own) {
				return "the own package is not in the list of the own packages that this layer can import"
			}
			return ""
		}
		if hasPathPrefix(rel, r.DenyOwn) {
			return "this layer must not import this own package"
		}
		return ""
	}
	if r.AllowList && !hasPathPrefix(module, r.Modules) && !hasPathPrefix(module, r.Transitive) {
		return fmt.Sprintf("the module %s is not on the allow list", module)
	}
	return ""
}

// hasPathPrefix tells whether path is one of the prefixes or is below one of
// them. A prefix matches whole path elements.
func hasPathPrefix(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func list(dir string, patterns []string) ([]listedPackage, error) {
	args := append([]string{"list", "-e", "-deps", "-json"}, patterns...)
	cmd := exec.CommandContext(context.Background(), "go", args...) //nolint:gosec // The arguments are the patterns of the layers.
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("go list %s: %w: %s", strings.Join(patterns, " "), err, stderr.String())
	}
	var pkgs []listedPackage
	dec := json.NewDecoder(&stdout)
	for {
		var p listedPackage
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read the go list output: %w", err)
		}
		if p.Error != nil {
			return nil, fmt.Errorf("go list: load error in %s: %s", p.ImportPath, p.Error.Err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		return nil, fmt.Errorf("go list %s: no packages", strings.Join(patterns, " "))
	}
	return pkgs, nil
}

// LayerRule returns the rule of a layer with an allow list.
func LayerRule(dir string, l Layer) Rule {
	return Rule{
		Dir: dir, Module: Module, AllowList: true, Own: l.Own, Modules: l.Modules, Transitive: l.Transitive, Forbidden: Forbidden,
	}
}

// HandlersRule returns the rule of the handlers. It has an allow list, as the
// rules of the 3 other layers.
func HandlersRule(dir string) Rule {
	return LayerRule(dir, Handlers)
}
