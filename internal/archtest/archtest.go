// Package archtest enforces the hexagonal boundaries of the codebase. Its
// tests run Check against the repository; the rules live here so they can
// also be tested against synthetic trees.
package archtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Module is the module path of this repository.
const Module = "github.com/Quinos2003/monsoon-exchange"

const (
	coreDomain  = Module + "/internal/core/domain"
	corePorts   = Module + "/internal/core/ports"
	coreService = Module + "/internal/core/service"
	coreRoot    = Module + "/internal/core"
	inbound     = Module + "/internal/adapters/inbound"
	outbound    = Module + "/internal/adapters/outbound"
	adapters    = Module + "/internal/adapters"
	cmdRoot     = Module + "/cmd"
)

// forbiddenCoreStd are standard-library packages (and their subpackages) that
// are infrastructure and belong in adapters, never in the core.
var forbiddenCoreStd = []string{
	"C", "crypto/tls", "database/sql", "expvar", "io/ioutil", "net", "os",
	"plugin", "syscall", "unsafe",
}

// nondeterministic packages may not be used by non-test core code; ids and
// randomness come through ports.
var nondeterministic = []string{"math/rand", "math/rand/v2", "crypto/rand"}

// wallClock are time functions core code must not call; time comes through a
// clock port. time.Time and time.Duration remain fine.
var wallClock = map[string]bool{
	"Now": true, "Since": true, "Until": true, "After": true, "AfterFunc": true,
	"Sleep": true, "NewTimer": true, "NewTicker": true, "Tick": true,
}

// within reports whether pkg is base or below it.
func within(pkg, base string) bool {
	return pkg == base || strings.HasPrefix(pkg, base+"/")
}

func withinAny(pkg string, bases []string) bool {
	for _, b := range bases {
		if within(pkg, b) {
			return true
		}
	}
	return false
}

var (
	stdOnce sync.Once
	stdSet  map[string]bool
	stdErr  error
)

// isStd reports whether p is a standard-library package, using `go list std`.
func isStd(p string) bool {
	stdOnce.Do(func() {
		out, err := exec.Command("go", "list", "std").Output()
		if err != nil {
			stdErr = err
			return
		}
		stdSet = map[string]bool{"C": true}
		for _, l := range strings.Fields(string(out)) {
			stdSet[l] = true
		}
	})
	if stdErr != nil {
		panic(fmt.Sprintf("go list std: %v", stdErr))
	}
	return stdSet[p]
}

// importRule returns why pkg (a package of this module) may not import imp,
// or "" if it may. test marks imports from _test.go files.
func importRule(pkg, imp string, test bool) string {
	switch {
	case within(pkg, coreRoot):
		if within(imp, Module) {
			var allowed []string
			switch {
			case within(pkg, coreDomain):
				allowed = []string{coreDomain}
			case within(pkg, corePorts):
				allowed = []string{coreDomain, corePorts}
			case within(pkg, coreService):
				allowed = []string{coreDomain, corePorts, coreService}
			}
			if !withinAny(imp, allowed) {
				return "core layer imports outside its allowed layers"
			}
			return ""
		}
		if !isStd(imp) {
			return "core may not import third-party modules"
		}
		if withinAny(imp, forbiddenCoreStd) {
			return "infra stdlib package belongs in an adapter"
		}
		if !test && withinAny(imp, nondeterministic) {
			return "randomness in core must come through a port"
		}
	case within(pkg, inbound):
		if within(imp, outbound) {
			return "inbound adapters may not import outbound adapters"
		}
	case within(pkg, outbound):
		if within(imp, inbound) {
			return "outbound adapters may not import inbound adapters"
		}
	}
	if !within(pkg, cmdRoot) && within(imp, cmdRoot) {
		return "only cmd may import cmd"
	}
	if within(imp, adapters) && !within(pkg, cmdRoot) && !within(pkg, adapters) {
		return "only cmd and adapters may import adapters"
	}
	return ""
}

// Check walks internal/ and cmd/ under moduleRoot (laid out like this module)
// and returns every rule violation, sorted.
func Check(moduleRoot string) ([]string, error) {
	var problems []string
	fset := token.NewFileSet()
	for _, top := range []string{"internal", "cmd"} {
		root := filepath.Join(moduleRoot, top)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if top == "cmd" && p == root {
					return fs.SkipDir
				}
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") {
				return nil
			}
			rel, err := filepath.Rel(moduleRoot, filepath.Dir(p))
			if err != nil {
				return err
			}
			pkg := path.Join(Module, filepath.ToSlash(rel))
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			problems = append(problems, checkFile(p, pkg, f)...)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Strings(problems)
	return problems, nil
}

func checkFile(file, pkg string, f *ast.File) []string {
	var out []string
	test := strings.HasSuffix(file, "_test.go")
	timeName := ""
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if why := importRule(pkg, p, test); why != "" {
			out = append(out, fmt.Sprintf("%s imports %q: %s", file, p, why))
		}
		if p == "time" {
			timeName = "time"
			if imp.Name != nil {
				timeName = imp.Name.Name
			}
		}
	}
	if !within(pkg, coreRoot) {
		return out
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok && !test && timeName != "" &&
				id.Name == timeName && wallClock[x.Sel.Name] {
				out = append(out, fmt.Sprintf("%s calls time.%s: use a clock port", file, x.Sel.Name))
			}
		case *ast.Ident:
			if within(pkg, coreDomain) && (x.Name == "float32" || x.Name == "float64") {
				out = append(out, fmt.Sprintf("%s uses %s: money and quantities are integers", file, x.Name))
			}
		}
		return true
	})
	return out
}

// TransitiveCoreDeps lists the non-test transitive dependencies of the core
// packages that are infra or third-party.
func TransitiveCoreDeps(moduleRoot string) ([]string, error) {
	cmd := exec.Command("go", "list", "-deps", "./internal/core/...")
	cmd.Dir = moduleRoot
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -deps: %w", err)
	}
	var bad []string
	for _, p := range strings.Fields(string(out)) {
		switch {
		case within(p, Module):
		case withinAny(p, []string{"net", "database/sql", "os/exec"}):
			bad = append(bad, p)
		case !isStd(p) && !strings.HasPrefix(p, "vendor/") && !strings.HasPrefix(p, "internal/"):
			bad = append(bad, p)
		}
	}
	return bad, nil
}
