// Package archtest enforces the hexagonal boundaries of the codebase. Its
// tests run Check and TransitiveCoreDeps against the repository; the rules
// live here so they can also be tested against synthetic trees.
//
// Import rules (all files, tests included):
//   - core/domain imports the standard library only.
//   - core/ports imports domain; core/service imports domain and ports.
//   - core never imports third-party modules, adapters, cmd, other internal
//     packages, or infrastructure stdlib (forbiddenCoreStd), and never uses
//     dot imports.
//   - inbound adapters import core domain, ports and service; outbound
//     adapters import core domain and ports only. Neither imports the other.
//   - only cmd imports adapters (besides adapters themselves); nothing but
//     cmd imports cmd. Every adapter package lives under inbound/ or
//     outbound/, so no shared third directory can bridge them.
//
// Determinism and money rules (non-test core files):
//   - no randomness packages, hash/maphash, wall-clock or timer calls,
//     time.Local, time.LoadLocation, context.WithTimeout or WithDeadline.
//   - no floating point: float/complex types, float literals, strconv float
//     conversions, big.Float, and from math only the integer limits.
//   - domain: no goroutines, select statements or channel types.
//
// TransitiveCoreDeps additionally checks the non-test dependency closure of
// the core with `go list -deps`. Both checks shell out to `go list`, so a Go
// toolchain must be on PATH.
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
var nondeterministic = []string{"math/rand", "math/rand/v2", "crypto/rand", "hash/maphash"}

// bannedCalls lists, per import path, the selectors non-test core code may
// not use, with the reason.
var bannedCalls = map[string]map[string]string{
	"time": setOf("use a clock port",
		"Now", "Since", "Until", "After", "AfterFunc", "Sleep", "NewTimer",
		"NewTicker", "Tick", "Local", "LoadLocation"),
	"context": setOf("deadlines read the wall clock; set them in adapters",
		"WithTimeout", "WithDeadline", "WithTimeoutCause", "WithDeadlineCause"),
	"strconv": setOf("money and quantities are integers",
		"ParseFloat", "FormatFloat", "AppendFloat", "ParseComplex", "FormatComplex"),
}

// mathIntConsts are the only math selectors core may use.
var mathIntConsts = setOf("",
	"MaxInt", "MinInt", "MaxInt8", "MinInt8", "MaxInt16", "MinInt16", "MaxInt32",
	"MinInt32", "MaxInt64", "MinInt64", "MaxUint", "MaxUint8", "MaxUint16",
	"MaxUint32", "MaxUint64")

// bannedSelector returns why non-test core code may not use sel from the
// package at importPath, or "".
func bannedSelector(importPath, sel string) string {
	const money = "money and quantities are integers"
	switch importPath {
	case "math":
		if _, ok := mathIntConsts[sel]; !ok {
			return money + "; only math integer limits are allowed"
		}
	case "math/big":
		if sel == "Float" || sel == "NewFloat" || sel == "ParseFloat" {
			return money
		}
	default:
		if why, ok := bannedCalls[importPath][sel]; ok {
			return why
		}
	}
	return ""
}

var floatTypes = map[string]bool{"float32": true, "float64": true, "complex64": true, "complex128": true}

func setOf(reason string, names ...string) map[string]string {
	m := make(map[string]string, len(names))
	for _, n := range names {
		m[n] = reason
	}
	return m
}

// rootSkipDirs are skipped only directly under the module root; testdata and
// dirs starting with "." or "_" are skipped at any depth, as go build does.
var rootSkipDirs = map[string]bool{"vendor": true, "node_modules": true, "client": true}

// within reports whether pkg is base or below it.
func within(pkg, base string) bool {
	return pkg == base || strings.HasPrefix(pkg, base+"/")
}

func withinAny(pkg string, bases ...string) bool {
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
		for l := range strings.FieldsSeq(string(out)) {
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
			if !withinAny(imp, allowed...) {
				return "core layer imports outside its allowed layers"
			}
			return ""
		}
		if !isStd(imp) {
			return "core may not import third-party modules"
		}
		if withinAny(imp, forbiddenCoreStd...) {
			return "infra stdlib package belongs in an adapter"
		}
		if !test && withinAny(imp, nondeterministic...) {
			return "nondeterminism in core must come through a port"
		}
	case within(pkg, inbound):
		if within(imp, outbound) {
			return "inbound adapters may not import outbound adapters"
		}
		if within(imp, coreRoot) && !withinAny(imp, coreDomain, corePorts, coreService) {
			return "inbound adapters import core domain, ports and service only"
		}
	case within(pkg, outbound):
		if within(imp, inbound) {
			return "outbound adapters may not import inbound adapters"
		}
		if within(imp, coreRoot) && !withinAny(imp, coreDomain, corePorts) {
			return "outbound adapters import core domain and ports only"
		}
	}
	if !within(pkg, cmdRoot) && within(imp, cmdRoot) {
		return "only cmd may import cmd"
	}
	if within(imp, adapters) && !withinAny(pkg, cmdRoot, adapters) {
		return "only cmd and adapters may import adapters"
	}
	return ""
}

// Check walks moduleRoot (laid out like this module) and returns every rule
// violation, sorted.
func Check(moduleRoot string) ([]string, error) {
	var problems []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(moduleRoot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			atRoot := filepath.Dir(p) == filepath.Clean(moduleRoot)
			if p != moduleRoot && ((atRoot && rootSkipDirs[name]) || name == "testdata" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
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
	sort.Strings(problems)
	return problems, nil
}

func checkFile(file, pkg string, f *ast.File) []string {
	var out []string
	add := func(format string, args ...any) {
		out = append(out, file+": "+fmt.Sprintf(format, args...))
	}
	test := strings.HasSuffix(file, "_test.go")
	core := within(pkg, coreRoot)
	// names maps a local import name to its import path.
	names := map[string]string{}
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if why := importRule(pkg, p, test); why != "" {
			add("imports %q: %s", p, why)
		}
		if core && imp.Name != nil && imp.Name.Name == "." {
			add("dot-imports %q: dot imports hide banned calls", p)
		}
		local := path.Base(p)
		if imp.Name != nil {
			local = imp.Name.Name
		}
		names[local] = p
	}
	if within(pkg, adapters) && !withinAny(pkg, inbound, outbound) {
		add("package %s is not under adapters/inbound or adapters/outbound", pkg)
	}
	if core && !withinAny(pkg, coreDomain, corePorts, coreService) {
		add("package %s is not a core layer (domain, ports, service)", pkg)
	}
	if !core || test {
		return out
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if ip, ok := names[id.Name]; ok {
					if why := bannedSelector(ip, x.Sel.Name); why != "" {
						add("uses %s.%s: %s", id.Name, x.Sel.Name, why)
					}
				}
			}
		case *ast.Ident:
			if floatTypes[x.Name] {
				add("uses %s: money and quantities are integers", x.Name)
			}
		case *ast.GoStmt, *ast.SelectStmt, *ast.ChanType:
			if within(pkg, coreDomain) {
				add("uses goroutines or channels: the domain is single-threaded and deterministic")
			}
		case *ast.BasicLit:
			if x.Kind == token.FLOAT || x.Kind == token.IMAG {
				add("has literal %s: money and quantities are integers", x.Value)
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
	for p := range strings.FieldsSeq(string(out)) {
		switch {
		case within(p, Module):
		case withinAny(p, "net", "database/sql", "os/exec"):
			bad = append(bad, p)
		case !isStd(p) && !strings.HasPrefix(p, "vendor/") && !strings.HasPrefix(p, "internal/"):
			bad = append(bad, p)
		}
	}
	return bad, nil
}
