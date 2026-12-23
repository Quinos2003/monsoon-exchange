package archtest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryRespectsArchitecture(t *testing.T) {
	problems, err := Check(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

func TestCoreTransitiveDepsAreClean(t *testing.T) {
	bad, err := TransitiveCoreDeps(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range bad {
		t.Errorf("core transitively depends on %s", p)
	}
}

func TestImportRule(t *testing.T) {
	cases := []struct {
		pkg, imp string
		test     bool
		bad      bool
	}{
		{coreDomain, "fmt", false, false},
		{coreDomain, "time", false, false},
		{coreDomain, corePorts, false, true},
		{coreDomain, coreService, false, true},
		{corePorts, coreDomain, false, false},
		{corePorts, coreService, false, true},
		{coreService, corePorts, false, false},
		{coreService, coreRoot, false, true},
		{coreDomain, coreRoot, false, true},
		{coreService, outbound + "/memory", false, true},
		{coreService, cmdRoot + "/monsoon", false, true},
		{coreService, "github.com/jackc/pgx/v5", false, true},
		{coreDomain, "database/sql", false, true},
		{coreDomain, "net/http", false, true},
		{coreDomain, "os", false, true},
		{coreDomain, "os/exec", false, true},
		{coreDomain, "unsafe", false, true},
		{coreDomain, "crypto/tls", false, true},
		{coreDomain, "math/rand/v2", false, true},
		{coreDomain, "math/rand/v2", true, false},
		{coreService, "crypto/rand", false, true},
		{inbound + "/ws", outbound + "/memory", false, true},
		{outbound + "/pg", inbound + "/ws", false, true},
		{outbound + "/pg", cmdRoot + "/monsoon", false, true},
		{outbound + "/pg", coreService, false, false},
		{Module + "/internal/testkit/x", outbound + "/memory", false, true},
		{cmdRoot + "/monsoon", outbound + "/memory", false, false},
		{cmdRoot + "/monsoon", inbound + "/ws", false, false},
	}
	for _, c := range cases {
		if got := importRule(c.pkg, c.imp, c.test) != ""; got != c.bad {
			t.Errorf("importRule(%s, %s, test=%v) bad=%v, want %v", c.pkg, c.imp, c.test, got, c.bad)
		}
	}
}

// TestCheckOnSyntheticTree builds a small module tree with known violations
// and checks Check reports exactly those.
func TestCheckOnSyntheticTree(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("internal/core/domain/ok.go", "package domain\nimport \"fmt\"\nvar _ = fmt.Sprint\n")
	write("internal/core/domain/aliased.go", "package domain\nimport db \"database/sql\"\nvar _ db.DB\n")
	write("internal/core/domain/blank.go", "package domain\nimport _ \"github.com/lib/pq\"\n")
	write("internal/core/domain/float.go", "package domain\nvar Price float64\n")
	write("internal/core/domain/rand_test.go", "package domain\nimport _ \"math/rand/v2\"\n")
	write("internal/core/domain/net_test.go", "package domain\nimport _ \"net/http\"\n")
	write("internal/core/service/clock.go", "package service\nimport t \"time\"\nvar _ = t.Now()\nvar _ t.Duration\n")
	write("internal/adapters/inbound/ws/ws.go", "package ws\nimport _ \""+outbound+"/memory\"\n")

	problems, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"aliased.go imports \"database/sql\"",
		"blank.go imports \"github.com/lib/pq\"",
		"float.go uses float64",
		"net_test.go imports \"net/http\"",
		"clock.go calls time.Now",
		"ws.go imports \"" + outbound + "/memory\"",
	}
	if len(problems) != len(want) {
		t.Fatalf("got %d problems, want %d:\n%s", len(problems), len(want), strings.Join(problems, "\n"))
	}
	for _, w := range want {
		found := false
		for _, p := range problems {
			if strings.Contains(p, w) {
				found = true
			}
		}
		if !found {
			t.Errorf("missing problem containing %q in:\n%s", w, strings.Join(problems, "\n"))
		}
	}
}
