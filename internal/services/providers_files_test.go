package services_test

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// R2 and R8: the provider adapters are imported only in the provider files of the
// composition root. The generic files do not import an adapter of a provider, so
// a new provider needs a new adapter, a new provider file, and an entry in the map
// of providers.go.
func TestR2_OnlyProviderFilesImportProviderAdapters(t *testing.T) {
	adapters := []string{"/internal/adapters/ses", "/internal/adapters/sesnotify", "/internal/adapters/sns", "/internal/adapters/smtp", "/internal/adapters/s3content"}
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no files: %v", err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "providers.go" || strings.HasPrefix(name, "providers_") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, a := range adapters {
				if strings.HasSuffix(path, a) {
					t.Errorf("%s imports %s: move the provider code to a provider file", name, path)
				}
			}
			if strings.HasPrefix(path, "github.com/aws/") {
				t.Errorf("%s imports %s", name, path)
			}
		}
	}
}
