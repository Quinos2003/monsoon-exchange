// Package archtest enforces the hexagonal boundaries of the codebase.
package archtest

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const module = "github.com/Quinos2003/monsoon-exchange"

// forbiddenStd lists standard-library packages that are infrastructure and
// therefore belong in adapters, not in the core.
var forbiddenStd = []string{
	"database/sql",
	"net",
	"os/exec",
	"os/signal",
	"syscall",
}

// TestCoreImportsNoInfra walks internal/core and fails if any file imports a
// third-party module, an adapter package, cmd/, or an infra stdlib package.
func TestCoreImportsNoInfra(t *testing.T) {
	root := filepath.Join("..", "core")
	fset := token.NewFileSet()
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		checked++
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if reason := violation(p); reason != "" {
				t.Errorf("%s imports %q: %s", path, p, reason)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked == 0 {
		t.Fatal("no Go files found under internal/core")
	}
}

func violation(p string) string {
	if strings.HasPrefix(p, module+"/") {
		if strings.HasPrefix(p, module+"/internal/core/") {
			return ""
		}
		return "core may only import core packages"
	}
	first, _, _ := strings.Cut(p, "/")
	if strings.Contains(first, ".") {
		return "core may not import third-party modules"
	}
	for _, f := range forbiddenStd {
		if p == f || strings.HasPrefix(p, f+"/") {
			return "infra stdlib package belongs in an adapter"
		}
	}
	return ""
}

func TestViolation(t *testing.T) {
	cases := map[string]bool{
		"fmt":                                  false,
		"errors":                               false,
		module + "/internal/core/domain":       false,
		module + "/internal/adapters/outbound": true,
		module + "/cmd/monsoon":                true,
		"github.com/jackc/pgx/v5":              true,
		"database/sql":                         true,
		"net/http":                             true,
		"os/exec":                              true,
	}
	for p, want := range cases {
		if got := violation(p) != ""; got != want {
			t.Errorf("violation(%q) = %v, want %v", p, got, want)
		}
	}
}
