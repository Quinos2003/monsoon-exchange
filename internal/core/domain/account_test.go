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
	}
	for _, id := range invalid {
		if err := id.Validate(); !errors.Is(err, ErrInvalidAccount) {
			t.Errorf("%q: want ErrInvalidAccount, got %v", id, err)
		}
	}
}

func TestMayGoNegative(t *testing.T) {
	if PlayerAccount("p", "a").MayGoNegative() || HoldAccount("p", "a").MayGoNegative() {
		t.Fatal("player and hold accounts must not go negative")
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
	if Mint.Port() != "" || Mint.Owner() != "" {
		t.Fatal("system account has no port or owner")
	}
	// Malformed ids have no kind, so they can never qualify to go negative.
	bad := AccountID("system:foo:bar")
	if bad.Kind() != "" || bad.MayGoNegative() {
		t.Fatalf("malformed %s classified as %q", bad, bad.Kind())
	}
}
