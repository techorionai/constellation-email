package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
)

// TestOnly is a function of an adapter that only test code can call (decision
// D8). A config value must not change the trust of the SNS adapter, and a
// production caller of the test options would break this rule. depguard stops a
// production file that imports resources/test, but it does not stop a call of an
// exported option. This check does.
type TestOnly struct {
	// Package is the import path of the adapter, from the root of the module.
	Package string
	// Name is the name of the function.
	Name string
}

// TestOnlyFunctions are the functions that only test code can call.
var TestOnlyFunctions = []TestOnly{
	{Package: Module + "/internal/adapters/sns", Name: "WithTestTrust"},
	{Package: Module + "/internal/adapters/ses", Name: "WithEmulatorMessageID"},
}

// TestOnlyViolation is a call of a test-only function in a file that is not test
// code.
type TestOnlyViolation struct {
	File     string
	Function string
}

// CheckTestOnly scans the Go files below root. Test code is a file with the
// suffix _test.go and a file below a directory resources/test. A call of a
// function in funcs from other code is a violation. The scan skips the
// directories testdata and .git, unless root is inside one.
func CheckTestOnly(root string, funcs []TestOnly) ([]TestOnlyViolation, error) {
	var out []TestOnlyViolation
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || (d.Name() == "testdata" && path != root) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if strings.HasSuffix(rel, "_test.go") || strings.HasPrefix(rel, "resources/test/") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		out = append(out, scanFile(f, rel, funcs)...)
		return nil
	})
	return out, err
}

// scanFile finds the selectors of the test-only functions. It matches the local
// name of the import of the adapter package.
func scanFile(f *ast.File, rel string, funcs []TestOnly) []TestOnlyViolation {
	var out []TestOnlyViolation
	for _, fn := range funcs {
		local := ""
		for _, imp := range f.Imports {
			if strings.Trim(imp.Path.Value, `"`) != fn.Package {
				continue
			}
			local = filepath.Base(fn.Package)
			if imp.Name != nil {
				local = imp.Name.Name
			}
		}
		if local == "" {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != fn.Name {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == local {
				out = append(out, TestOnlyViolation{File: rel, Function: fn.Package + "." + fn.Name})
			}
			return true
		})
	}
	return out
}
