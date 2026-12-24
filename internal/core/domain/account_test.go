package domain

import (
	"errors"
	"testing"
)

func TestAccountValidate(t *testing.T) {
	valid := []AccountID{
		PlayerAccount("kaveri", "asha"),
		HoldAccount("kaveri", "bot-1"),
		Mint,
		SystemAccount("tax_sink"),
		CargoAccount("asha", "c-17"),
	}
	for _, id := range valid {
		if err := id.Validate(); err != nil {
			t.Errorf("%s: unexpected error %v", id, err)
		}
	}
	invalid := []AccountID{
		"", "player", "player:kaveri", "player:kaveri:asha:x", "system:a:b",
		"bank:kaveri:asha", "player:Kaveri:asha", "player:kaveri:", "player::asha",
		"player:kaveri:system", "hold:kaveri:system",
		"cargo:asha", "cargo:system:c1", "cargo:asha:c1:x", "cargo:asha:C1",
	}
	for _, id := range invalid {
		if err := id.Validate(); !errors.Is(err, ErrInvalidAccount) {
			t.Errorf("%q: want ErrInvalidAccount, got %v", id, err)
		}
	}
}

func TestMayGoNegative(t *testing.T) {
	if PlayerAccount("p", "a").MayGoNegative() || HoldAccount("p", "a").MayGoNegative() || CargoAccount("a", "c").MayGoNegative() {
		t.Fatal("player, hold and cargo accounts must not go negative")
	}
	if !Mint.MayGoNegative() {
		t.Fatal("system accounts may go negative")
	}
}

func TestAccountParts(t *testing.T) {
	h := HoldAccount("kaveri", "asha")
	if h.Kind() != KindHold || h.Port() != "kaveri" || h.Owner() != "asha" {
		t.Fatalf("bad parts for %s", h)
	}
	c := CargoAccount("asha", "c-17")
	if c.Kind() != KindCargo || c.Port() != "" || c.Owner() != "asha" || c.Caravan() != "c-17" {
		t.Fatalf("bad parts for %s", c)
	}
	if h.Caravan() != "" {
		t.Fatal("hold account has no caravan")
	}
	if Mint.Port() != "" || Mint.Owner() != "" {
		t.Fatal("system account has no port or owner")
	}
	// Malformed ids have no kind, so they can never qualify to go negative.
	bad := AccountID("system:foo:bar")
	if bad.Kind() != "" || bad.MayGoNegative() {
		t.Fatalf("malformed %s classified as %q", bad, bad.Kind())
	}
}
