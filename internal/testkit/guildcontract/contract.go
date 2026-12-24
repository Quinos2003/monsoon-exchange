// Package guildcontract is the behaviour every ports.GuildStore must have.
package guildcontract

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Run executes the scenarios. newStore must return an empty store.
func Run(t *testing.T, newStore func(t *testing.T) ports.GuildStore) {
	t.Run("Membership", func(t *testing.T) { membership(t, newStore(t)) })
	t.Run("ControlCompareAndSet", func(t *testing.T) { control(t, newStore(t)) })
}

func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("got %v, want %v", err, target)
	}
}

func membership(t *testing.T, s ports.GuildStore) {
	ctx := t.Context()
	if err := s.Create(ctx, "tide", "asha"); err != nil {
		t.Fatal(err)
	}
	want(t, s.Create(ctx, "tide", "ravi"), ports.ErrGuildExists)
	want(t, s.Create(ctx, "reef", "asha"), ports.ErrInGuild)
	want(t, s.Join(ctx, "nope", "ravi", 10), ports.ErrUnknownGuild)
	if err := s.Join(ctx, "tide", "ravi", 2); err != nil {
		t.Fatal(err)
	}
	want(t, s.Join(ctx, "tide", "meera", 2), ports.ErrGuildFull)
	want(t, s.Join(ctx, "tide", "ravi", 10), ports.ErrInGuild)
	if g, err := s.GuildOf(ctx, "ravi"); err != nil || g != "tide" {
		t.Fatalf("guild of ravi %q %v", g, err)
	}
	if g, err := s.GuildOf(ctx, "nobody"); err != nil || g != "" {
		t.Fatalf("guild of nobody %q %v", g, err)
	}
	if m, err := s.Members(ctx, "tide"); err != nil || !reflect.DeepEqual(m, []string{"asha", "ravi"}) {
		t.Fatalf("members %v %v", m, err)
	}
	if err := s.Leave(ctx, "ravi"); err != nil {
		t.Fatal(err)
	}
	want(t, s.Leave(ctx, "ravi"), ports.ErrNotInGuild)
	if err := s.Join(ctx, "tide", "meera", 2); err != nil {
		t.Fatalf("a freed seat: %v", err)
	}
	_, err := s.Members(ctx, "nope")
	want(t, err, ports.ErrUnknownGuild)
}

func control(t *testing.T, s ports.GuildStore) {
	ctx := t.Context()
	for g, founder := range map[string]string{"tide": "asha", "reef": "ravi"} {
		if err := s.Create(ctx, g, founder); err != nil {
			t.Fatal(err)
		}
	}
	if cs, err := s.Controls(ctx); err != nil || len(cs) != 0 {
		t.Fatalf("empty %v %v", cs, err)
	}
	first := domain.Control{Port: "kaveri", Guild: "tide", Stake: domain.MinClaimStake, TaxBps: 0}
	want(t, s.SetControl(ctx, first, 5), ports.ErrControlMoved)
	if err := s.SetControl(ctx, first, 0); err != nil {
		t.Fatal(err)
	}
	second := domain.Control{Port: "kaveri", Guild: "reef", Stake: first.MinChallenge(), TaxBps: 250}
	want(t, s.SetControl(ctx, second, 0), ports.ErrControlMoved)
	if err := s.SetControl(ctx, second, first.Stake); err != nil {
		t.Fatal(err)
	}
	other := domain.Control{Port: "saltmere", Guild: "tide", Stake: domain.MinClaimStake, TaxBps: 100}
	if err := s.SetControl(ctx, other, 0); err != nil {
		t.Fatal(err)
	}
	cs, err := s.Controls(ctx)
	if err != nil || !reflect.DeepEqual(cs, []domain.Control{second, other}) {
		t.Fatalf("controls %+v %v", cs, err)
	}
	if reflect.ValueOf(first).NumField() != 4 {
		t.Fatal("domain.Control gained a field: store it and cover it here")
	}
}
