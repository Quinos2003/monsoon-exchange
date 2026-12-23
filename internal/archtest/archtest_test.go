package archtest

import (
	"os"
	"path/filepath"
	"slices"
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
		{outbound + "/pg", coreService, false, true},
		{outbound + "/pg", corePorts, false, false},
		{outbound + "/pg", coreDomain, false, false},
		{inbound + "/ws", coreService, false, false},
		{inbound + "/ws", corePorts, false, false},
		{coreDomain, "hash/maphash", false, true},
		{coreDomain, Module + "/internal/archtest", false, true},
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

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, src := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCheckOnSyntheticTree builds a small module tree with known violations
// and checks Check reports exactly those, and nothing for the clean files.
func TestCheckOnSyntheticTree(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"internal/core/domain/ok.go":          "package domain\nimport \"math\"\nconst Big = math.MaxInt64\n",
		"internal/core/domain/aliased.go":     "package domain\nimport db \"database/sql\"\nvar _ db.DB\n",
		"internal/core/domain/blank.go":       "package domain\nimport _ \"github.com/lib/pq\"\n",
		"internal/core/domain/float.go":       "package domain\nvar Price float64\n",
		"internal/core/domain/literal.go":     "package domain\nvar Rate = 1.5\n",
		"internal/core/domain/sqrt.go":        "package domain\nimport m \"math\"\nvar _ = m.Sqrt(4)\n",
		"internal/core/domain/two.go":         "package domain\nimport \"os\"\nvar _ = os.Args\nvar X complex128\n",
		"internal/core/domain/rand_test.go":   "package domain\nimport _ \"math/rand/v2\"\nvar _ = 0.5\n",
		"internal/core/domain/net_test.go":    "package domain\nimport _ \"net/http\"\n",
		"internal/core/ports/arch.go":         "package ports\nimport _ \"" + Module + "/internal/archtest\"\n",
		"internal/core/service/clock.go":      "package service\nimport t \"time\"\nvar _ = t.Now()\nvar _ t.Duration\n",
		"internal/core/service/dot.go":        "package service\nimport . \"time\"\nvar _ Duration\n",
		"internal/core/service/ctx.go":        "package service\nimport \"context\"\nvar _, _ = context.WithTimeout(nil, 0)\n",
		"internal/core/service/float.go":      "package service\nimport \"strconv\"\nvar _, _ = strconv.ParseFloat(\"1\", 64)\n",
		"internal/core/engine/engine.go":      "package engine\n",
		"internal/adapters/inbound/ws/ws.go":  "package ws\nimport _ \"" + outbound + "/memory\"\n",
		"internal/adapters/outbound/pg/pg.go": "package pg\nimport \"time\"\nvar _ = time.Now()\nvar f float64 = 1.5\nvar _ = f\n",
		"node_modules/x/x.go":                 "package x\nimport _ \"net\"\n",
		".git/hooks/h.go":                     "package hooks\nimport _ \"net\"\n",
		"internal/core/domain/.cache/c.go":    "package cache\nimport _ \"net\"\n",
		"client/src/x.go":                     "package x\nimport _ \"net\"\n",
	})

	problems, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"aliased.go: imports \"database/sql\"":    1,
		"blank.go: imports \"github.com/lib/pq\"": 1,
		"float.go: uses float64":                  1,
		"literal.go: has literal 1.5":             1,
		"sqrt.go: uses m.Sqrt":                    1,
		"two.go: ":                                2,
		"net_test.go: imports \"net/http\"":       1,
		"arch.go: imports":                        1,
		"clock.go: uses t.Now":                    1,
		"dot.go: dot-imports":                     1,
		"ctx.go: uses context.WithTimeout":        1,
		"float.go: uses strconv.ParseFloat":       1,
		"engine.go: package":                      1,
		"ws.go: imports":                          1,
	}
	total := 0
	for w, n := range want {
		got := 0
		for _, p := range problems {
			if strings.Contains(p, w) {
				got++
			}
		}
		if got != n {
			t.Errorf("%d problems containing %q, want %d", got, w, n)
		}
		total += n
	}
	if len(problems) != total {
		t.Errorf("got %d problems, want %d:\n%s", len(problems), total, strings.Join(problems, "\n"))
	}
}

// TestCheckFollowups covers nested skip dirs, the math allowlist, big.Float,
// a bridging adapter directory and concurrency in the domain.
func TestCheckFollowups(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"internal/core/service/client/c.go":           "package client\nimport _ \"github.com/jackc/pgx/v5\"\n",
		"internal/core/domain/vendor/v.go":            "package vendor\nimport _ \"net\"\n",
		"internal/adapters/inbound/node_modules/n.go": "package node_modules\nimport _ \"" + outbound + "/memory\"\n",
		"internal/core/domain/testdata/t.go":          "package t\nimport _ \"net\"\n",
		"internal/core/domain/_old/o.go":              "package o\nimport _ \"net\"\n",
		"internal/core/domain/ints.go":                "package domain\nimport \"math\"\nconst A, B, C = math.MaxInt64, math.MinInt32, math.MaxUint16\n",
		"internal/core/domain/sin.go":                 "package domain\nimport \"math\"\nvar _ = math.Sin\nvar _ = math.IsNaN\nconst P = math.Pi\n",
		"internal/core/domain/big.go":                 "package domain\nimport \"math/big\"\nvar _ = big.NewFloat\nvar _ big.Int\nvar _ big.Rat\n",
		"internal/core/domain/conc.go":                "package domain\nfunc F(c chan int) { go F(c); select {} }\n",
		"internal/core/service/conc.go":               "package service\nfunc F(c chan int) { go F(c) }\n",
		"internal/adapters/shared/s.go":               "package shared\nimport _ \"" + outbound + "/memory\"\n",
	})
	problems, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"client/c.go: ":                   1,
		"vendor/v.go: ":                   1,
		"node_modules/n.go: ":             1,
		"sin.go: uses math.":              3,
		"big.go: uses big.NewFloat":       1,
		"domain/conc.go: uses goroutines": 3,
		"shared/s.go: package":            1,
	}
	total := 0
	for w, n := range want {
		got := 0
		for _, p := range problems {
			if strings.Contains(p, w) {
				got++
			}
		}
		if got != n {
			t.Errorf("%d problems containing %q, want %d", got, w, n)
		}
		total += n
	}
	if len(problems) != total {
		t.Errorf("got %d problems, want %d:\n%s", len(problems), total, strings.Join(problems, "\n"))
	}
}

func TestBannedSelector(t *testing.T) {
	cases := map[[2]string]bool{
		{"math", "MaxInt64"}: false, {"math", "MinInt"}: false, {"math", "MaxUint32"}: false,
		{"math", "Sin"}: true, {"math", "IsNaN"}: true, {"math", "Pi"}: true, {"math", "Abs"}: true,
		{"math/big", "NewFloat"}: true, {"math/big", "Float"}: true, {"math/big", "NewInt"}: false,
		{"time", "Now"}: true, {"time", "Duration"}: false, {"context", "WithTimeout"}: true,
		{"context", "WithCancel"}: false, {"strconv", "Itoa"}: false,
	}
	for c, bad := range cases {
		if got := bannedSelector(c[0], c[1]) != ""; got != bad {
			t.Errorf("bannedSelector(%s, %s) = %v, want %v", c[0], c[1], got, bad)
		}
	}
}

// TestTransitiveDepsCatchesThirdParty builds a throwaway module whose core
// imports a locally replaced fake dependency.
func TestTransitiveDepsCatchesThirdParty(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":                         "module " + Module + "\n\ngo 1.22\n\nrequire example.com/fake v0.0.0\n\nreplace example.com/fake => ./fake\n",
		"fake/go.mod":                    "module example.com/fake\n\ngo 1.22\n",
		"fake/fake.go":                   "package fake\n",
		"internal/core/domain/domain.go": "package domain\nimport _ \"example.com/fake\"\n",
	})
	bad, err := TransitiveCoreDeps(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(bad, "example.com/fake") {
		t.Fatalf("third-party dep not reported; got %v", bad)
	}
}

func TestCheckWithoutInternalDir(t *testing.T) {
	problems, err := Check(t.TempDir())
	if err != nil || len(problems) != 0 {
		t.Fatalf("empty tree: %v %v", problems, err)
	}
}

// TestTransitiveDepsCatchesNet builds a throwaway module whose core imports a
// package that pulls in net, and checks the transitive scan reports it.
func TestTransitiveDepsCatchesNet(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		"go.mod":                         "module " + Module + "\n\ngo 1.22\n",
		"internal/core/service/mail.go":  "package service\nimport _ \"log/syslog\"\n",
		"internal/core/domain/domain.go": "package domain\n",
	})
	bad, err := TransitiveCoreDeps(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(bad, "net") {
		t.Fatalf("net not reported; got %v", bad)
	}
}
