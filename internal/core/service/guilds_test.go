package service

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// guildMap is a minimal ports.GuildStore; adapters run the contract.
type guildMap struct {
	of       map[string]string
	guilds   map[string]bool
	controls map[string]domain.Control
	failSet  error
}

func newGuildMap() *guildMap {
	return &guildMap{of: map[string]string{}, guilds: map[string]bool{}, controls: map[string]domain.Control{}}
}

func (m *guildMap) Create(_ context.Context, g, founder string) error {
	if m.guilds[g] {
		return ports.ErrGuildExists
	}
	if m.of[founder] != "" {
		return ports.ErrInGuild
	}
	m.guilds[g], m.of[founder] = true, g
	return nil
}

func (m *guildMap) Join(_ context.Context, g, p string, max int) error {
	if !m.guilds[g] {
		return ports.ErrUnknownGuild
	}
	if m.of[p] != "" {
		return ports.ErrInGuild
	}
	m.of[p] = g
	return nil
}

func (m *guildMap) Leave(_ context.Context, p string) error {
	if m.of[p] == "" {
		return ports.ErrNotInGuild
	}
	delete(m.of, p)
	return nil
}

func (m *guildMap) GuildOf(_ context.Context, p string) (string, error) { return m.of[p], nil }

func (m *guildMap) Members(_ context.Context, g string) ([]string, error) {
	var out []string
	for p, pg := range m.of {
		if pg == g {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (m *guildMap) SetControl(_ context.Context, c domain.Control, prev int64) error {
	if err := m.failSet; err != nil {
		m.failSet = nil
		return err
	}
	if m.controls[c.Port].Stake != prev {
		return ports.ErrControlMoved
	}
	m.controls[c.Port] = c
	return nil
}

func (m *guildMap) Controls(context.Context) ([]domain.Control, error) {
	var out []domain.Control
	for _, c := range m.controls {
		out = append(out, c)
	}
	return out, nil
}

func newTestGuilds(t *testing.T) (*Guilds, *mapLedger, *guildMap) {
	t.Helper()
	l, s := newMapLedger(), newGuildMap()
	g, err := NewGuilds(context.Background(), s, l, domain.Coast())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"asha", "ravi", "meera"} {
		l.fund(p, domain.Coin, 10*domain.MinClaimStake)
	}
	return g, l, s
}

func TestClaimAndChallengePorts(t *testing.T) {
	ctx := context.Background()
	g, l, s := newTestGuilds(t)
	if err := g.Create(ctx, "system", "asha"); !errors.Is(err, domain.ErrInvalidGuild) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake); !errors.Is(err, ports.ErrNotInGuild) {
		t.Fatalf("got %v", err)
	}
	if err := g.Create(ctx, "tide", "asha"); err != nil {
		t.Fatal(err)
	}
	if err := g.Create(ctx, "reef", "ravi"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Claim(ctx, "asha", "atlantis", domain.MinClaimStake); !errors.Is(err, ErrUnknownPort) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake-1); !errors.Is(err, ErrStakeTooLow) {
		t.Fatalf("got %v", err)
	}
	c, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake)
	if err != nil || c.Guild != "tide" {
		t.Fatalf("%+v %v", c, err)
	}
	if _, err := g.SetTax(ctx, "ravi", "kaveri", 100); !errors.Is(err, ErrNotHolder) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.SetTax(ctx, "asha", "kaveri", domain.MaxTaxBps+1); !errors.Is(err, domain.ErrInvalidTax) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.SetTax(ctx, "asha", "kaveri", 300); err != nil || g.TaxBps("kaveri") != 300 {
		t.Fatalf("tax %d %v", g.TaxBps("kaveri"), err)
	}
	if _, err := g.Claim(ctx, "asha", "kaveri", 2*domain.MinClaimStake); !errors.Is(err, ErrAlreadyHeld) {
		t.Fatalf("got %v", err)
	}
	if _, err := g.Claim(ctx, "ravi", "kaveri", domain.MinClaimStake*3/2-1); !errors.Is(err, ErrStakeTooLow) {
		t.Fatalf("got %v", err)
	}
	// A crash after paying the stake but before recording control: the
	// retry replays the stake and completes the claim.
	s.failSet = errors.New("disk on fire")
	if _, err := g.Claim(ctx, "ravi", "kaveri", domain.MinClaimStake*3/2); err == nil {
		t.Fatal("store failure hidden")
	}
	c, err = g.Claim(ctx, "ravi", "kaveri", domain.MinClaimStake*3/2)
	if err != nil || c.Guild != "reef" || c.TaxBps != 300 {
		t.Fatalf("challenge %+v %v", c, err)
	}
	if got := bal(l, domain.StakeSink, domain.Coin); got != domain.MinClaimStake*5/2 {
		t.Fatalf("stakes %d: a retry paid twice", got)
	}
	if len(g.Controls()) != 1 || s.controls["kaveri"].Guild != "reef" {
		t.Fatalf("controls %+v", g.Controls())
	}
	// Control survives a restart.
	again, _ := NewGuilds(ctx, s, l, domain.Coast())
	if again.TaxBps("kaveri") != 300 || again.TaxBps("saltmere") != 0 {
		t.Fatal("control not reloaded")
	}
}

func TestTaxedFillsPayTheSinkAndPayOutEachSeason(t *testing.T) {
	ctx := context.Background()
	g, l, s := newTestGuilds(t)
	_ = g.Create(ctx, "tide", "asha")
	if _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake); err != nil {
		t.Fatal(err)
	}
	if _, err := g.SetTax(ctx, "asha", "kaveri", 500); err != nil {
		t.Fatal(err)
	}
	x := open(t, l, &counterEpochs{})
	x.SetTaxPolicy(g)
	l.fund("ravi", domain.Rice, 10)
	before := bal(l, domain.PlayerAccount("kaveri", "ravi"), domain.Coin)
	if _, err := x.Place(bg, domain.Rice, domain.PlaceOrder{Player: "ravi", ClientOrderID: "s", Side: domain.Sell, Type: domain.Limit, Price: 1000, Qty: 4}); err != nil {
		t.Fatal(err)
	}
	if _, err := x.Place(bg, domain.Rice, domain.PlaceOrder{Player: "meera", ClientOrderID: "b", Side: domain.Buy, Type: domain.Limit, Price: 1000, Qty: 4}); err != nil {
		t.Fatal(err)
	}
	if got := bal(l, domain.PlayerAccount("kaveri", "ravi"), domain.Coin) - before; got != 3800 {
		t.Fatalf("seller netted %d, want 4000 less 5%%", got)
	}
	if bal(l, domain.TaxSink("kaveri"), domain.Coin) != 200 {
		t.Fatal("tax not collected")
	}
	if _, began, err := g.SeasonTick(ctx, 10); !began || err != nil {
		t.Fatalf("first tick: %v %v", began, err)
	}
	if bal(l, domain.GuildAccount("tide"), domain.Coin) != 200 || bal(l, domain.TaxSink("kaveri"), domain.Coin) != 0 {
		t.Fatal("not paid out")
	}
	if _, began, _ := g.SeasonTick(ctx, 11); began {
		t.Fatal("paid twice in one season")
	}
	// A restarted service in the same season repeats the same payout key
	// and amount: a replay, nothing moves.
	restart, _ := NewGuilds(ctx, s, l, domain.Coast())
	if _, _, err := restart.SeasonTick(ctx, 12); err != nil {
		t.Fatal(err)
	}
	if bal(l, domain.GuildAccount("tide"), domain.Coin) != 200 {
		t.Fatal("restart paid again")
	}
	season, began, err := g.SeasonTick(ctx, domain.SeasonTicks)
	if season != domain.PreMonsoon || !began || err != nil {
		t.Fatalf("%v %v %v", season, began, err)
	}
	// Coin is conserved: every cowrie is with a player, a hold, a guild or
	// a system account, and they sum to zero.
	var total int64
	for k, v := range l.bal {
		if k.Asset == domain.Coin {
			total += v
		}
	}
	if total != 0 {
		t.Fatalf("coin sums to %d", total)
	}
}

func TestMonsoonClosesSeaAndSlowsRoads(t *testing.T) {
	ctx := context.Background()
	w, _, _ := newTestWorld(t)
	monsoon := int64(2 * domain.SeasonTicks)
	rice := map[domain.Asset]int64{domain.Rice: 1}
	if _, err := w.Dispatch(ctx, monsoon, "asha", "kaveri", "ambergate", rice, 0); !errors.Is(err, ErrRouteClosed) {
		t.Fatalf("sailed in the monsoon: %v", err)
	}
	road, err := w.Dispatch(ctx, monsoon, "asha", "kaveri", "saltmere", rice, 0)
	if err != nil || road.Speed != RoadSpeed/2 {
		t.Fatalf("road %+v %v", road, err)
	}
	if sea, err := w.Dispatch(ctx, 0, "asha", "kaveri", "ambergate", rice, 0); err != nil || sea.Speed != SeaSpeed {
		t.Fatalf("dry season sea %+v %v", sea, err)
	}
}

// slowControls blocks SetControl until released, signalling when it starts.
type slowControls struct {
	*guildMap
	entered, release chan struct{}
}

func (s slowControls) SetControl(ctx context.Context, c domain.Control, prev int64) error {
	close(s.entered)
	<-s.release
	return s.guildMap.SetControl(ctx, c, prev)
}

// TestTaxReadsDoNotWaitOnClaims: every exchange fill reads the tax rate,
// so a claim stuck in the store must not hold it up.
func TestTaxReadsDoNotWaitOnClaims(t *testing.T) {
	ctx := context.Background()
	l, m := newMapLedger(), newGuildMap()
	store := slowControls{guildMap: m, entered: make(chan struct{}), release: make(chan struct{})}
	g, err := NewGuilds(ctx, store, l, domain.Coast())
	if err != nil {
		t.Fatal(err)
	}
	l.fund("asha", domain.Coin, 10*domain.MinClaimStake)
	if err := g.Create(ctx, "traders", "asha"); err != nil {
		t.Fatal(err)
	}
	claimed := make(chan error, 1)
	go func() { _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake); claimed <- err }()
	<-store.entered // the claim now hangs in the store
	read := make(chan int64, 1)
	go func() { read <- g.TaxBps("kaveri") }()
	select {
	case <-read:
	case <-time.After(5 * time.Second):
		t.Fatal("a claim stuck in the store blocked tax reads")
	}
	close(store.release)
	if err := <-claimed; err != nil {
		t.Fatal(err)
	}
}

// TestClaimRetryWithDifferentStakeOrMember: after a store failure leaves a
// stake paid but control unset, a retry by a teammate or with a different
// amount is not stuck on the first attempt's key; it is a new stake.
func TestClaimRetryWithDifferentStakeOrMember(t *testing.T) {
	ctx := context.Background()
	g, l, s := newTestGuilds(t)
	if err := g.Create(ctx, "tide", "asha"); err != nil {
		t.Fatal(err)
	}
	if err := g.Join(ctx, "tide", "meera"); err != nil {
		t.Fatal(err)
	}
	s.failSet = errors.New("disk on fire")
	if _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake); err == nil {
		t.Fatal("store failure hidden")
	}
	c, err := g.Claim(ctx, "meera", "kaveri", domain.MinClaimStake+100)
	if err != nil || c.Guild != "tide" || c.Stake != domain.MinClaimStake+100 {
		t.Fatalf("teammate's claim after a failure: %+v %v", c, err)
	}
	if got := bal(l, domain.StakeSink, domain.Coin); got != 2*domain.MinClaimStake+100 {
		t.Fatalf("stakes %d: want both attempts spent", got)
	}
}

// TestSeasonPayoutRetriedUntilPaid: a payout that fails at the boundary is
// retried on later ticks of the same season, not a season later.
func TestSeasonPayoutRetriedUntilPaid(t *testing.T) {
	ctx := context.Background()
	g, l, _ := newTestGuilds(t)
	if err := g.Create(ctx, "tide", "asha"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Claim(ctx, "asha", "kaveri", domain.MinClaimStake); err != nil {
		t.Fatal(err)
	}
	l.bal[domain.BalanceKey{Account: domain.TaxSink("kaveri"), Asset: domain.Coin}] = 300
	l.retryable = 1
	if _, began, err := g.SeasonTick(ctx, 10); !began || err == nil {
		t.Fatalf("failed payout not reported: %v %v", began, err)
	}
	if _, began, err := g.SeasonTick(ctx, 11); !began || err != nil {
		t.Fatalf("payout not retried in the same season: %v %v", began, err)
	}
	if bal(l, domain.GuildAccount("tide"), domain.Coin) != 300 {
		t.Fatal("not paid")
	}
	if _, began, _ := g.SeasonTick(ctx, 12); began {
		t.Fatal("season still open after a full payout")
	}
}
