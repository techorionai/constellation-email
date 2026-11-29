package archtest_test

import (
	"reflect"
	"testing"

	"github.com/techorionai/constellation-email/internal/archtest"
)

// U17 (names): the 4 core layers have no word of a provider in an identifier or a
// string literal, and no direct import of an AWS package or of golang.org/x/text.
func TestU17_CoreLayersHaveNoProviderName(t *testing.T) {
	for _, dir := range archtest.CoreDirs {
		v, err := archtest.CheckNames("../../"+dir, archtest.ProviderWords, archtest.DirectImportDenied)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range v {
			t.Errorf("%s/%s", dir, x)
		}
	}
	if len(archtest.ProviderWords) == 0 {
		t.Fatal("the list of provider words is empty")
	}
}

// U17 (fixtures): a domain type SESReceipt, a string "s3://bucket/key", an
// identifier awsRegion, an AWS import, and a golang.org/x/text import each fail. A
// file with the letters inside other words passes.
func TestU17_NameFixtures(t *testing.T) {
	for _, tc := range []struct {
		dir, kind, word string
	}{
		{"domainses", "identifier", "ses"},
		{"appstring", "string", "s3"},
		{"handlerident", "identifier", "aws"},
		{"importaws", "import", "github.com/aws/"},
		{"importtext", "import", "golang.org/x/text"},
	} {
		t.Run(tc.dir, func(t *testing.T) {
			v, err := archtest.CheckNames("testdata/names/"+tc.dir, archtest.ProviderWords, archtest.DirectImportDenied)
			if err != nil {
				t.Fatal(err)
			}
			if len(v) == 0 {
				t.Fatal("no violation")
			}
			found := false
			for _, x := range v {
				found = found || x.Kind == tc.kind && x.Word == tc.word
			}
			if !found {
				t.Fatalf("no %s violation for %q: %+v", tc.kind, tc.word, v)
			}
		})
	}
	v, err := archtest.CheckNames("testdata/names/clean", archtest.ProviderWords, archtest.DirectImportDenied)
	if err != nil || len(v) != 0 {
		t.Fatalf("clean fixture: %+v, %v", v, err)
	}
}

// The name rule splits at case changes, digits stay in the word, and an upper
// case run ends before a capitalized word.
func TestSplitWordsViaCheck(t *testing.T) {
	for name, want := range map[string]bool{
		"SESReceipt": true, "awsRegion": true, "S3Client": true, "newSNSTopic": true, "AmazonThing": true,
		"Passes": false, "Sessions": false, "Uses": false, "assess": false, "Rules": false,
	} {
		v := archtest.ProviderWordIn(name, archtest.ProviderWords)
		if (v != "") != want {
			t.Errorf("%s: word = %q, want found = %v", name, v, want)
		}
	}
	_ = reflect.TypeOf(0)
}
