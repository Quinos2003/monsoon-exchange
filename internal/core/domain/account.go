package domain

import (
	"fmt"
	"strings"
)

// AccountKind classifies ledger accounts.
type AccountKind string

const (
	// KindPlayer is a player's spendable balance at a port.
	KindPlayer AccountKind = "player"
	// KindHold holds a player's funds reserved by resting orders at a port.
	KindHold AccountKind = "hold"
	// KindCargo is what one of a player's caravans carries. It belongs to no
	// port: it moves with the caravan.
	KindCargo AccountKind = "cargo"
	// KindGuild is a guild's treasury. It belongs to no port.
	KindGuild AccountKind = "guild"
	// KindSystem is a game-owned account (mint, sinks). Only system
	// accounts may carry a negative balance.
	KindSystem AccountKind = "system"
)

// AccountID names a ledger account. Formats:
//
//	player:<port>:<name>
//	hold:<port>:<name>
//	cargo:<name>:<caravan>
//	guild:<guild>
//	system:<name>
type AccountID string

// PlayerAccount returns the spendable account of player at port.
func PlayerAccount(port, player string) AccountID {
	return AccountID("player:" + port + ":" + player)
}

// HoldAccount returns the order-reservation account of player at port.
func HoldAccount(port, player string) AccountID {
	return AccountID("hold:" + port + ":" + player)
}

// CargoAccount returns the cargo hold of player's caravan.
func CargoAccount(player, caravan string) AccountID {
	return AccountID("cargo:" + player + ":" + caravan)
}

// GuildAccount returns a guild's treasury.
func GuildAccount(guild string) AccountID { return AccountID("guild:" + guild) }

// TaxSink returns the system account a port's trade tax collects in.
func TaxSink(port string) AccountID { return SystemAccount(taxSinkPrefix + port) }

const taxSinkPrefix = "tax-"

// IsTaxSink reports whether id is some port's tax sink.
func IsTaxSink(id AccountID) bool {
	a, err := ParseAccount(id)
	return err == nil && a.Kind == KindSystem && strings.HasPrefix(a.Owner, taxSinkPrefix) && len(a.Owner) > len(taxSinkPrefix)
}

// StakeSink is where guilds' port claim stakes go.
var StakeSink = SystemAccount("stakes")

// SystemAccount returns a game-owned account.
func SystemAccount(name string) AccountID {
	return AccountID("system:" + name)
}

// Mint is the system account goods and coins are created from.
var Mint = SystemAccount("mint")

// ReservedPlayer may not be used as a player name, so ids logged without
// their kind prefix cannot be mistaken for system accounts.
const ReservedPlayer = "system"

// Account is a parsed AccountID.
type Account struct {
	Kind    AccountKind
	Port    string // player and hold accounts only
	Owner   string // player name, or the system account's name
	Caravan string // cargo accounts only
}

// ParseAccount validates id and splits it into its parts.
func ParseAccount(id AccountID) (Account, error) {
	parts := strings.Split(string(id), ":")
	want := 3
	switch AccountKind(parts[0]) {
	case KindPlayer, KindHold, KindCargo:
	case KindSystem, KindGuild:
		want = 2
	default:
		return Account{}, fmt.Errorf("%w: %q has unknown kind", ErrInvalidAccount, string(id))
	}
	if len(parts) != want {
		return Account{}, fmt.Errorf("%w: %q is malformed", ErrInvalidAccount, string(id))
	}
	for _, p := range parts[1:] {
		if !validName(p) {
			return Account{}, fmt.Errorf("%w: %q has an invalid segment %q", ErrInvalidAccount, string(id), p)
		}
	}
	if want == 2 {
		return Account{Kind: AccountKind(parts[0]), Owner: parts[1]}, nil
	}
	if AccountKind(parts[0]) == KindCargo {
		if parts[1] == ReservedPlayer {
			return Account{}, fmt.Errorf("%w: player name %q is reserved", ErrInvalidAccount, ReservedPlayer)
		}
		return Account{Kind: KindCargo, Owner: parts[1], Caravan: parts[2]}, nil
	}
	if parts[2] == ReservedPlayer {
		return Account{}, fmt.Errorf("%w: player name %q is reserved", ErrInvalidAccount, ReservedPlayer)
	}
	return Account{Kind: AccountKind(parts[0]), Port: parts[1], Owner: parts[2]}, nil
}

// MayGoNegative reports whether the account is allowed a negative balance.
func (a Account) MayGoNegative() bool { return a.Kind == KindSystem }

// Validate checks the account id format.
func (id AccountID) Validate() error {
	_, err := ParseAccount(id)
	return err
}

// Kind returns the account's kind, or "" if the id is malformed.
func (id AccountID) Kind() AccountKind {
	a, _ := ParseAccount(id)
	return a.Kind
}

// Port returns the port of a player or hold account, or "" otherwise.
func (id AccountID) Port() string {
	a, _ := ParseAccount(id)
	return a.Port
}

// Owner returns the player of a player, hold or cargo account, or ""
// otherwise.
func (id AccountID) Owner() string {
	if a, _ := ParseAccount(id); a.Kind != KindSystem && a.Kind != KindGuild {
		return a.Owner
	}
	return ""
}

// Caravan returns the caravan of a cargo account, or "" otherwise.
func (id AccountID) Caravan() string {
	a, _ := ParseAccount(id)
	return a.Caravan
}

// MayGoNegative reports whether the account is allowed a negative balance.
// Malformed ids never may.
func (id AccountID) MayGoNegative() bool {
	a, err := ParseAccount(id)
	return err == nil && a.MayGoNegative()
}

// validName accepts 1-64 chars of [a-z0-9_-].
func validName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '-') {
			return false
		}
	}
	return true
}

// ValidName reports whether s is a valid port or player name.
func ValidName(s string) bool { return validName(s) }
