package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// ProviderWords are the words that no identifier and no string literal of the
// domain, the ports, the application layer, and the handlers can have (decision
// D14). An import check does not find a provider type that uses only the
// standard library, for example domain.SESReceipt. A name check finds it. The
// list of allowed names is empty.
var ProviderWords = []string{"ses", "sns", "s3", "aws", "amazon"}

// CoreDirs are the directories of the 4 core layers, from the root of the
// module.
var CoreDirs = []string{"internal/domain", "internal/ports", "internal/app", "internal/handlers"}

// DirectImportDenied are the import path prefixes that a file of a core layer
// cannot import, also if the allow list of a layer permits the module as a
// dependency of another module.
var DirectImportDenied = []string{"github.com/aws/", "golang.org/x/text"}

// NameViolation is one word of a provider in a name, a string, or an import.
type NameViolation struct {
	// File is the path of the file, from the checked directory.
	File string
	Line int
	// Kind is identifier, string, or import.
	Kind string
	// Text is the identifier, the string, or the import path.
	Text string
	// Word is the provider word, or the import prefix.
	Word string
}

func (v NameViolation) String() string {
	return fmt.Sprintf("%s:%d: the %s %q has the provider word %q", v.File, v.Line, v.Kind, v.Text, v.Word)
}

// splitWords splits a text at the characters that are not letters or digits, at
// the changes from a lower case letter to an upper case letter, and in an upper
// case run before an upper case letter that a lower case letter follows. A digit
// stays in its word, so S3Client has the words S3 and Client. The words are in
// lower case.
func splitWords(s string) []string {
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(s)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && len(cur) > 0 {
			prev := runes[i-1]
			nextLower := i+1 < len(runes) && unicode.IsLower(runes[i+1])
			if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return words
}

// providerWord returns the provider word that the text has, or an empty text.
func providerWord(text string, banned []string) string {
	for _, w := range splitWords(text) {
		for _, b := range banned {
			if w == b {
				return b
			}
		}
	}
	return ""
}

// CheckNames reads the non-test Go files below dir with go/parser and returns
// each identifier and each string literal that has a word of banned. It also
// returns each import of a file that matches a prefix of deniedImports.
// Comments are not checked. A file with the header "Code generated" is not
// checked. A directory named testdata is not read.
func CheckNames(dir string, banned, deniedImports []string) ([]NameViolation, error) {
	var out []NameViolation
	fset := token.NewFileSet()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // The path comes from a walk of the checked directory.
		if err != nil {
			return err
		}
		if strings.Contains(string(src[:min(len(src), 400)]), "Code generated") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		rel, _ := filepath.Rel(dir, path)
		rel = filepath.ToSlash(rel)
		add := func(pos token.Pos, kind, text, word string) {
			out = append(out, NameViolation{File: rel, Line: fset.Position(pos).Line, Kind: kind, Text: text, Word: word})
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			for _, prefix := range deniedImports {
				if strings.HasPrefix(p, prefix) {
					add(imp.Pos(), "import", p, prefix)
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ImportSpec:
				// An import path is checked by prefix above.
				return false
			case *ast.Ident:
				if w := providerWord(x.Name, banned); w != "" {
					add(x.Pos(), "identifier", x.Name, w)
				}
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					text := x.Value
					if u, err := strconv.Unquote(x.Value); err == nil {
						text = u
					}
					if w := providerWord(text, banned); w != "" {
						add(x.Pos(), "string", text, w)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].File != out[j].File {
			return out[i].File < out[j].File
		}
		return out[i].Line < out[j].Line
	})
	return out, nil
}

// ProviderWordIn returns the provider word that the text has, or an empty text.
func ProviderWordIn(text string, banned []string) string { return providerWord(text, banned) }
