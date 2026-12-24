package domain

import (
	"errors"
	"fmt"
)

// Guild errors.
var (
	ErrInvalidGuild = errors.New("invalid guild")
	ErrInvalidTax   = errors.New("tax rate out of range")
)

// Guild and port control rules. Coin amounts in cowries.
const (
	// MaxTaxBps caps a port's trade tax, in basis points of the fill.
	MaxTaxBps = 500
	// MinClaimStake is the least a guild can stake to claim a free port.
	MinClaimStake = 500 * CowriesPerCoin
	// MaxGuildMembers caps a guild's size.
	MaxGuildMembers = 50
)

// ValidGuildName reports whether s can name a guild.
func ValidGuildName(s string) bool { return ValidName(s) && s != ReservedPlayer }

// TaxOn returns the tax on a fill of coin cowries at bps, rounded down. For
// any rate up to MaxTaxBps it is below coin, so a seller always nets
// something.
func TaxOn(coin, bps int64) int64 {
	if bps <= 0 || coin <= 0 {
		return 0
	}
	return coin/10_000*bps + coin%10_000*bps/10_000
}

// Control is who holds a port: the guild, what it staked to take it, and
// the tax it set.
type Control struct {
	Port   string
	Guild  string
	Stake  int64
	TaxBps int64
}

// Validate checks a control record.
func (c Control) Validate() error {
	switch {
	case !ValidName(c.Port):
		return fmt.Errorf("%w: port", ErrInvalidGuild)
	case !ValidGuildName(c.Guild):
		return fmt.Errorf("%w: guild name", ErrInvalidGuild)
	case c.Stake < MinClaimStake:
		return fmt.Errorf("%w: stake below %d", ErrInvalidGuild, MinClaimStake)
	case c.TaxBps < 0 || c.TaxBps > MaxTaxBps:
		return ErrInvalidTax
	}
	return nil
}

// MinChallenge is the stake needed to take a port from its holder: half as
// much again as the holder staked.
func (c Control) MinChallenge() int64 { return c.Stake + c.Stake/2 }

// StakeEntry is a guild member paying a claim stake into StakeSink. Stakes
// are spent, not held: they buy control and are never returned.
func StakeEntry(key, port, player string, stake int64) (JournalEntry, error) {
	e, err := Transfer(key, EntryFee, PlayerAccount(port, player), StakeSink, Coin, stake)
	if err != nil {
		return JournalEntry{}, err
	}
	return e, e.Validate()
}

// PayoutEntry moves a port's collected tax to the controlling guild.
func PayoutEntry(key, port, guild string, coin int64) (JournalEntry, error) {
	e, err := Transfer(key, EntryPayout, TaxSink(port), GuildAccount(guild), Coin, coin)
	if err != nil {
		return JournalEntry{}, err
	}
	return e, e.Validate()
}
