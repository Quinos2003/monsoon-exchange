package service

import (
	"errors"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

func TestFaucetGrantsOnce(t *testing.T) {
	l := newMapLedger()
	f := NewFaucet(l, "kaveri", 5000, map[domain.Asset]int64{domain.Rice: 20, domain.Salt: 0})
	for i := 0; i < 3; i++ {
		if err := f.Grant(bg, "asha"); err != nil {
			t.Fatal(err)
		}
	}
	if l.get(domain.PlayerAccount, "asha", domain.Coin) != 5000 || l.get(domain.PlayerAccount, "asha", domain.Rice) != 20 {
		t.Fatalf("balances %v", l.bal)
	}
	if err := f.Grant(bg, "system"); !errors.Is(err, domain.ErrInvalidAccount) {
		t.Fatalf("reserved player: %v", err)
	}
}
