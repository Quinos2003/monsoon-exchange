package service

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

type mapPlayers map[string][]byte

func (m mapPlayers) Register(_ context.Context, name string, h []byte, max int) error {
	if _, ok := m[name]; ok {
		return ports.ErrPlayerExists
	}
	if len(m) >= max {
		return ports.ErrPlayerLimit
	}
	m[name] = h
	return nil
}

func (m mapPlayers) SecretHash(_ context.Context, name string) ([]byte, bool, error) {
	h, ok := m[name]
	return h, ok, nil
}

func (m mapPlayers) Delete(_ context.Context, name string) error {
	delete(m, name)
	return nil
}

// countingLedger counts posts.
type countingLedger struct {
	*mapLedger
	posts int
	fail  error
}

func (c *countingLedger) Post(ctx context.Context, actor string, e domain.JournalEntry) (domain.Receipt, error) {
	c.posts++
	if c.fail != nil {
		return domain.Receipt{}, c.fail
	}
	return c.mapLedger.Post(ctx, actor, e)
}

var secretA = bytes.Repeat([]byte{7}, MinSecretLen)

func TestRegisterGrantsOnceInOneEntry(t *testing.T) {
	l := &countingLedger{mapLedger: newMapLedger()}
	p := NewPlayers(mapPlayers{}, l, "kaveri", Purse{domain.Coin: 5000, domain.Rice: 20, domain.Salt: 0}, 10)
	if err := p.Register(bg, "asha", secretA); err != nil {
		t.Fatal(err)
	}
	if l.posts != 1 || l.get(domain.PlayerAccount, "asha", domain.Coin) != 5000 || l.get(domain.PlayerAccount, "asha", domain.Rice) != 20 {
		t.Fatalf("posts %d, balances %v", l.posts, l.bal)
	}
	if err := p.Register(bg, "asha", secretA); !errors.Is(err, ports.ErrPlayerExists) {
		t.Fatalf("second registration: %v", err)
	}
	for i := 0; i < 3; i++ {
		if err := p.Verify(bg, "asha", secretA); err != nil {
			t.Fatal(err)
		}
	}
	if l.posts != 1 {
		t.Fatalf("returning player cost %d posts", l.posts-1)
	}
}

func TestVerifyRejectsWrongOrUnknown(t *testing.T) {
	p := NewPlayers(mapPlayers{}, newMapLedger(), "kaveri", nil, 10)
	if err := p.Register(bg, "asha", secretA); err != nil {
		t.Fatal(err)
	}
	wrong := bytes.Repeat([]byte{8}, MinSecretLen)
	for _, c := range []struct {
		name   string
		secret []byte
	}{{"asha", wrong}, {"asha", nil}, {"ravi", secretA}, {"Bad Name", secretA}} {
		if err := p.Verify(bg, c.name, c.secret); !errors.Is(err, ErrBadCredentials) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestRegisterValidatesAndCaps(t *testing.T) {
	p := NewPlayers(mapPlayers{}, newMapLedger(), "kaveri", nil, 1)
	if err := p.Register(bg, "system", secretA); !errors.Is(err, domain.ErrInvalidAccount) {
		t.Fatalf("reserved name: %v", err)
	}
	if err := p.Register(bg, "asha", secretA[:8]); !errors.Is(err, ErrWeakSecret) {
		t.Fatalf("short secret: %v", err)
	}
	if err := p.Register(bg, "asha", secretA); err != nil {
		t.Fatal(err)
	}
	if err := p.Register(bg, "ravi", secretA); !errors.Is(err, ports.ErrPlayerLimit) {
		t.Fatalf("cap: %v", err)
	}
}

func TestFailedGrantUndoesRegistration(t *testing.T) {
	store := mapPlayers{}
	l := &countingLedger{mapLedger: newMapLedger(), fail: errors.New("ledger down")}
	p := NewPlayers(store, l, "kaveri", Purse{domain.Coin: 1}, 10)
	if err := p.Register(bg, "asha", secretA); err == nil {
		t.Fatal("registration succeeded without its grant")
	}
	if _, ok := store["asha"]; ok {
		t.Fatal("name stayed claimed")
	}
}
