package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Guild errors.
var (
	ErrAlreadyHeld = errors.New("your guild already holds that port")
	ErrStakeTooLow = errors.New("stake too low")
	ErrNotHolder   = errors.New("your guild does not hold that port")
)

// GuildActor scopes guild ledger entries.
const GuildActor = "guilds"

// Guilds runs guilds, port claims, port taxes and the season's tax payout.
// Claims and tax changes are serialised here: one process owns guild state,
// as one process owns each port's exchange.
type Guilds struct {
	store  ports.GuildStore
	ledger ports.Ledger
	world  domain.World

	// claimMu serialises Claim and SetTax across their ledger and store
	// calls. mu guards only the in-memory fields and is never held across
	// I/O, because TaxBps takes it on every exchange fill.
	claimMu  sync.Mutex
	mu       sync.Mutex
	controls map[string]domain.Control // by port; read by TaxBps on every fill
	season   int64                     // start tick of the season last paid out
}

func (g *Guilds) control(port string) (domain.Control, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c, ok := g.controls[port]
	return c, ok
}

func (g *Guilds) setControl(c domain.Control) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.controls[c.Port] = c
}

// NewGuilds loads port control from store.
func NewGuilds(ctx context.Context, store ports.GuildStore, ledger ports.Ledger, world domain.World) (*Guilds, error) {
	g := &Guilds{store: store, ledger: ledger, world: world, controls: map[string]domain.Control{}, season: -1}
	cs, err := store.Controls(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range cs {
		g.controls[c.Port] = c
	}
	return g, nil
}

// Create founds a guild.
func (g *Guilds) Create(ctx context.Context, guild, founder string) error {
	if !domain.ValidGuildName(guild) {
		return fmt.Errorf("%w: name %q", domain.ErrInvalidGuild, guild)
	}
	return g.store.Create(ctx, guild, founder)
}

// Join adds player to guild.
func (g *Guilds) Join(ctx context.Context, guild, player string) error {
	return g.store.Join(ctx, guild, player, domain.MaxGuildMembers)
}

// Leave takes player out of their guild.
func (g *Guilds) Leave(ctx context.Context, player string) error { return g.store.Leave(ctx, player) }

// GuildOf returns player's guild, or "".
func (g *Guilds) GuildOf(ctx context.Context, player string) (string, error) {
	return g.store.GuildOf(ctx, player)
}

// Members lists a guild's members.
func (g *Guilds) Members(ctx context.Context, guild string) ([]string, error) {
	return g.store.Members(ctx, guild)
}

// Controls lists controlled ports, sorted by port.
func (g *Guilds) Controls() []domain.Control {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]domain.Control, 0, len(g.controls))
	for _, c := range g.controls {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out
}

// TaxBps implements ports.TaxPolicy.
func (g *Guilds) TaxBps(port string) int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.controls[port].TaxBps
}

// Claim has player stake coin, from their account at port, to take port
// for their guild. A free port needs domain.MinClaimStake; a held one
// needs the holder's MinChallenge. The stake is spent. Its ledger key
// names the port, the stake it displaces, the guild, the player and the
// amount, so retrying the same claim never pays twice, and the control
// record changes only if nobody claimed in between. The new holder keeps
// the old tax rate until it sets its own, and takes the port's till: tax
// collected since the last payout, at any rate, is paid to whoever holds
// the port when the season turns.
func (g *Guilds) Claim(ctx context.Context, player, port string, stake int64) (domain.Control, error) {
	if _, ok := g.world.Port(port); !ok {
		return domain.Control{}, fmt.Errorf("%w: %s", ErrUnknownPort, port)
	}
	guild, err := g.store.GuildOf(ctx, player)
	if err != nil {
		return domain.Control{}, err
	}
	if guild == "" {
		return domain.Control{}, ports.ErrNotInGuild
	}
	g.claimMu.Lock()
	defer g.claimMu.Unlock()
	cur, held := g.control(port)
	need := int64(domain.MinClaimStake)
	switch {
	case held && cur.Guild == guild:
		return domain.Control{}, ErrAlreadyHeld
	case held:
		need = cur.MinChallenge()
	}
	if stake < need {
		return domain.Control{}, fmt.Errorf("%w: need %d", ErrStakeTooLow, need)
	}
	next := domain.Control{Port: port, Guild: guild, Stake: stake, TaxBps: cur.TaxBps}
	if err := next.Validate(); err != nil {
		return domain.Control{}, err
	}
	// The key holds everything the entry does, so an identical retry
	// replays, and a different one (another member, another amount) is a
	// new stake the player chose rather than a key stuck forever.
	key := "stake:" + port + ":" + strconv.FormatInt(cur.Stake, 10) + ":" + guild + ":" + player + ":" + strconv.FormatInt(stake, 10)
	e, err := domain.StakeEntry(key, port, player, stake)
	if err == nil {
		_, err = g.ledger.Post(ctx, GuildActor, e)
	}
	if err != nil {
		return domain.Control{}, err
	}
	if err := g.store.SetControl(ctx, next, cur.Stake); err != nil {
		return domain.Control{}, err
	}
	g.setControl(next)
	return next, nil
}

// SetTax sets the tax at a port held by player's guild.
func (g *Guilds) SetTax(ctx context.Context, player, port string, bps int64) (domain.Control, error) {
	if bps < 0 || bps > domain.MaxTaxBps {
		return domain.Control{}, domain.ErrInvalidTax
	}
	guild, err := g.store.GuildOf(ctx, player)
	if err != nil {
		return domain.Control{}, err
	}
	g.claimMu.Lock()
	defer g.claimMu.Unlock()
	cur, held := g.control(port)
	if !held || guild == "" || cur.Guild != guild {
		return domain.Control{}, ErrNotHolder
	}
	next := cur
	next.TaxBps = bps
	if err := g.store.SetControl(ctx, next, cur.Stake); err != nil {
		return domain.Control{}, err
	}
	g.setControl(next)
	return next, nil
}

// SeasonTick pays each held port's collected tax to its guild when a new
// season starts. It returns the season and whether it just began. The
// payout key names the port and season, so each port is paid at most once
// per season, even across restarts. The season counts as paid only when
// every port's payout succeeded; until then each tick retries, and ports
// already paid replay or conflict harmlessly. After a restart the first
// tick runs a payout for the current season: a port that had nothing to
// pay at the boundary is paid then, early, and one already paid waits for
// the next season for tax collected since.
func (g *Guilds) SeasonTick(ctx context.Context, tick int64) (domain.Season, bool, error) {
	season, start := domain.SeasonAt(tick)
	g.mu.Lock()
	changed := start != g.season
	controls := make([]domain.Control, 0, len(g.controls))
	for _, c := range g.controls {
		controls = append(controls, c)
	}
	g.mu.Unlock()
	if !changed {
		return season, false, nil
	}
	sort.Slice(controls, func(i, j int) bool { return controls[i].Port < controls[j].Port })
	var errs []error
	for _, c := range controls {
		collected, err := g.ledger.Balance(ctx, domain.TaxSink(c.Port), domain.Coin)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if collected <= 0 {
			continue
		}
		key := "payout:" + c.Port + ":" + strconv.FormatInt(start, 10)
		e, err := domain.PayoutEntry(key, c.Port, c.Guild, collected)
		if err == nil {
			_, err = g.ledger.Post(ctx, GuildActor, e)
		}
		// A conflict means this season's payout was made before a restart
		// and more tax has come in since: it waits for the next season.
		if err != nil && !errors.Is(err, domain.ErrIdempotencyConflict) {
			errs = append(errs, fmt.Errorf("payout %s: %w", c.Port, err))
		}
	}
	if len(errs) > 0 {
		return season, true, errors.Join(errs...)
	}
	g.mu.Lock()
	g.season = start
	g.mu.Unlock()
	return season, true, nil
}
