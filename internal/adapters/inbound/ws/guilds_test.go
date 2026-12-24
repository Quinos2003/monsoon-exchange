package ws

import (
	"context"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

type fakeGuilds struct {
	of       map[string]string
	controls []domain.Control
	err      error
}

func (f *fakeGuilds) Create(_ context.Context, g, p string) error {
	if f.err != nil {
		return f.err
	}
	f.of[p] = g
	return nil
}
func (f *fakeGuilds) Join(_ context.Context, g, p string) error { return f.Create(context.Background(), g, p) }
func (f *fakeGuilds) Leave(_ context.Context, p string) error   { delete(f.of, p); return f.err }
func (f *fakeGuilds) GuildOf(_ context.Context, p string) (string, error) {
	return f.of[p], nil
}
func (f *fakeGuilds) Members(_ context.Context, g string) ([]string, error) {
	var out []string
	for p, pg := range f.of {
		if pg == g {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakeGuilds) Claim(_ context.Context, p, port string, stake int64) (domain.Control, error) {
	if f.err != nil {
		return domain.Control{}, f.err
	}
	c := domain.Control{Port: port, Guild: f.of[p], Stake: stake}
	f.controls = []domain.Control{c}
	return c, nil
}
func (f *fakeGuilds) SetTax(_ context.Context, p, port string, bps int64) (domain.Control, error) {
	if f.err != nil {
		return domain.Control{}, f.err
	}
	f.controls[0].TaxBps = bps
	return f.controls[0], nil
}
func (f *fakeGuilds) Controls() []domain.Control { return f.controls }

func TestGuildCommandsAndRealm(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{})
	fg := &fakeGuilds{of: map[string]string{}}
	g.AttachGuilds(fg, func() int64 { return 2*domain.SeasonTicks + 7 })
	ctx := context.Background()
	c := newClient(g, "10.0.0.1")
	g.handle(ctx, c, Inbound{Type: "hello", Player: "asha"})
	msgs := drain(c)
	var realm Realm
	var guild GuildMsg
	for _, m := range msgs {
		switch v := m.(type) {
		case Realm:
			realm = v
		case GuildMsg:
			guild = v
		}
	}
	if realm.Season != "monsoon" || realm.SeaOpen || realm.SeasonEnds != 3*domain.SeasonTicks || guild.Guild != "" {
		t.Fatalf("realm %+v guild %+v", realm, guild)
	}
	other := newClient(g, "10.0.0.2")
	g.handle(ctx, other, Inbound{Type: "hello", Player: "ravi"})
	drain(other)

	g.handle(ctx, c, Inbound{Type: "guild-create", ReqID: "1", Guild: "tide"})
	if m := drain(c); types(m) != "[ws.GuildMsg]" || m[0].(GuildMsg).Guild != "tide" || m[0].(GuildMsg).ReqID != "1" {
		t.Fatalf("create %s", types(m))
	}
	g.handle(ctx, c, Inbound{Type: "claim", ReqID: "2", Port: "kaveri", Stake: domain.MinClaimStake})
	if m := drain(c); types(m) != "[ws.Balances ws.Realm]" || m[1].(Realm).Controls[0].Guild != "tide" {
		t.Fatalf("claim %s", types(m))
	}
	if m := drain(other); types(m) != "[ws.Realm]" {
		t.Fatalf("others not told: %s", types(m))
	}
	g.handle(ctx, c, Inbound{Type: "tax", ReqID: "3", Port: "kaveri", Bps: 250})
	if m := drain(c); types(m) != "[ws.Realm]" || m[0].(Realm).Controls[0].TaxBps != 250 {
		t.Fatalf("tax %s", types(m))
	}
	g.handle(ctx, c, Inbound{Type: "claim", ReqID: "4", Port: "atlantis"})
	if e := lastError(t, c); e.Code != CodeUnknownPort {
		t.Fatalf("got %+v", e)
	}
	for err, code := range map[error]string{
		domain.ErrInvalidGuild: CodeBadGuild, ports.ErrGuildExists: CodeGuildTaken, ports.ErrUnknownGuild: CodeNoGuild,
		ports.ErrNotInGuild: CodeNoGuild, ports.ErrInGuild: CodeInGuild, ports.ErrGuildFull: CodeGuildFull,
		service.ErrStakeTooLow: CodeStakeTooLow, service.ErrAlreadyHeld: CodeAlreadyHeld, service.ErrNotHolder: CodeNotHolder,
		domain.ErrInvalidTax: CodeBadTax, ports.ErrControlMoved: CodeContested, service.ErrRouteClosed: CodeRouteClosed,
	} {
		if errorCode(err) != code || codeMessages[code] == "" {
			t.Errorf("%v maps to %s", err, errorCode(err))
		}
	}
	fg.err = ports.ErrGuildExists
	g.handle(ctx, c, Inbound{Type: "guild-create", ReqID: "5", Guild: "tide"})
	if e := lastError(t, c); e.Code != CodeGuildTaken {
		t.Fatalf("got %+v", e)
	}
}
