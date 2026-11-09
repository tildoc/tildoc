// Package separation guards that the main application knows nothing about
// what its plugins do.
package separation

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var forbidden = regexp.MustCompile(`(?i)\bocr\b|tildoc-ocr|tesseract|ocrmypdf|pdftotext|ghostscript|searchable_pdf|image_only_pdf`)

func TestMainApplicationIsUnawareOfOCR(t *testing.T) {
	root := filepath.Join("..", "..")
	skip := func(p string) bool {
		return strings.HasSuffix(p, "_test.go") || strings.HasSuffix(p, ".test.js") || strings.Contains(p, "internal/testutil") || strings.Contains(p, "/vendor/")
	}
	for _, dir := range []string{"internal", "cmd", "web/src", "Dockerfile"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || skip(filepath.ToSlash(p)) {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(b), "\n") {
				if forbidden.MatchString(line) {
					t.Errorf("%s:%d: %s", p, i+1, strings.TrimSpace(line))
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
