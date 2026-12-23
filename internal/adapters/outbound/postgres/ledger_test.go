package postgres

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/ledgercontract"
)

// DatabaseURLEnv names the Postgres URL used by these tests. Start one with
// scripts/test-postgres.sh. Tests skip when it is unset.
const DatabaseURLEnv = "MONSOON_TEST_DATABASE_URL"

var schemaSeq atomic.Int64

// testPool returns a pool confined to a fresh, migrated schema that is
// dropped when the test ends.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	url := os.Getenv(DatabaseURLEnv)
	if url == "" {
		t.Skipf("%s not set; run scripts/test-postgres.sh", DatabaseURLEnv)
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	schema := fmt.Sprintf("t_%d_%d", os.Getpid(), schemaSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 16
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

func harness(t *testing.T) ledgercontract.Harness {
	pool := testPool(t)
	s := NewLedgerStore(pool)
	ctx := context.Background()
	return ledgercontract.Harness{
		Store: s,
		Corrupt: func(k domain.BalanceKey, v int64) {
			if _, err := pool.Exec(ctx, `INSERT INTO ledger_balances (account, asset, balance) VALUES ($1, $2, $3)
				ON CONFLICT (account, asset) DO UPDATE SET balance = EXCLUDED.balance`,
				string(k.Account), string(k.Asset), v); err != nil {
				t.Fatal(err)
			}
		},
		FailNextAppend: s.FailNextAppend,
		JournalLen: func() int {
			var n int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM ledger_entries`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
	}
}

func TestLedgerStoreContract(t *testing.T) {
	ledgercontract.Run(t, harness)
}

func TestMigrateIsIdempotent(t *testing.T) {
	pool := testPool(t)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
}

var (
	ctx  = context.Background()
	asha = domain.PlayerAccount("kaveri", "asha")
)

func mint(key string, amount int64) domain.JournalEntry {
	e, err := domain.Transfer(key, domain.EntryMint, domain.Mint, asha, domain.Coin, amount)
	if err != nil {
		panic(err)
	}
	return e
}

func appendDirect(s *LedgerStore, actor string, e domain.JournalEntry) error {
	d, err := e.Deltas()
	if err != nil {
		return err
	}
	return s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.AppendEntry(ctx, actor, e, e.Fingerprint(), d)
		return err
	})
}

// TestDuplicateKeyMapsToPortError proves the unique (actor, key) constraint
// surfaces as ErrDuplicateKey, independent of the service's lookup.
func TestDuplicateKeyMapsToPortError(t *testing.T) {
	s := NewLedgerStore(testPool(t))
	if err := appendDirect(s, "a", mint("k", 5)); err != nil {
		t.Fatal(err)
	}
	if err := appendDirect(s, "a", mint("k", 6)); !errors.Is(err, ports.ErrDuplicateKey) {
		t.Fatalf("want ErrDuplicateKey, got %v", err)
	}
	if err := appendDirect(s, "b", mint("k", 6)); err != nil {
		t.Fatalf("other actor, same key: %v", err)
	}
	if v, _ := s.Balance(ctx, domain.BalanceKey{Account: asha, Asset: domain.Coin}); v != 11 {
		t.Fatalf("balance %d, want 11", v)
	}
}

// TestNegativeDeltaRejectedAndRolledBack calls AppendEntry directly with a
// delta that overdraws a player, bypassing the service's check.
func TestNegativeDeltaRejectedAndRolledBack(t *testing.T) {
	s := NewLedgerStore(testPool(t))
	if err := appendDirect(s, "a", mint("seed", 5)); err != nil {
		t.Fatal(err)
	}
	e, _ := domain.Transfer("over", domain.EntryHold, asha, domain.HoldAccount("kaveri", "asha"), domain.Coin, 8)
	if err := appendDirect(s, "a", e); !errors.Is(err, ports.ErrNegativeBalance) {
		t.Fatalf("want ErrNegativeBalance, got %v", err)
	}
	snap, err := s.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Balances[domain.BalanceKey{Account: asha, Asset: domain.Coin}] != 5 || len(snap.PostingSums) != 2 {
		t.Fatalf("overdraft partly committed: %+v", snap)
	}
	// The CHECK constraint is a backstop even when MayGoNegative lies.
	d, _ := e.Deltas()
	for i := range d {
		d[i].MayGoNegative = true
	}
	err = s.InTx(ctx, func(tx ports.LedgerTx) error {
		_, err := tx.AppendEntry(ctx, "a", e, e.Fingerprint(), d)
		return err
	})
	if !errors.Is(err, ports.ErrNegativeBalance) {
		t.Fatalf("constraint backstop: want ErrNegativeBalance, got %v", err)
	}
}
