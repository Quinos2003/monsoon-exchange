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
	// KindSystem is a game-owned account (mint, sinks). Only system
	// accounts may carry a negative balance.
	KindSystem AccountKind = "system"
)

// AccountID names a ledger account. Formats:
//
//	player:<port>:<name>
//	hold:<port>:<name>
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

// SystemAccount returns a game-owned account.
func SystemAccount(name string) AccountID {
	return AccountID("system:" + name)
}

// Mint is the system account goods and coins are created from.
var Mint = SystemAccount("mint")

// Kind returns the account's kind, or "" if the id is malformed.
func (id AccountID) Kind() AccountKind {
	if id.Validate() != nil {
		return ""
	}
	k, _, _ := strings.Cut(string(id), ":")
	return AccountKind(k)
}

// Port returns the port of a player or hold account, or "" otherwise.
func (id AccountID) Port() string {
	if k := id.Kind(); k != KindPlayer && k != KindHold {
		return ""
	}
	return strings.Split(string(id), ":")[1]
}

// Owner returns the player of a player or hold account, or "" otherwise.
func (id AccountID) Owner() string {
	if k := id.Kind(); k != KindPlayer && k != KindHold {
		return ""
	}
	return strings.Split(string(id), ":")[2]
}

// MayGoNegative reports whether the account is allowed a negative balance.
func (id AccountID) MayGoNegative() bool { return id.Kind() == KindSystem }

// Validate checks the account id format.
func (id AccountID) Validate() error {
	parts := strings.Split(string(id), ":")
	want := 3
	switch AccountKind(parts[0]) {
	case KindPlayer, KindHold:
	case KindSystem:
		want = 2
	default:
		return fmt.Errorf("%w: %q has unknown kind", ErrInvalidAccount, string(id))
	}
	if len(parts) != want {
		return fmt.Errorf("%w: %q is malformed", ErrInvalidAccount, string(id))
	}
	for _, p := range parts[1:] {
		if !validName(p) {
			return fmt.Errorf("%w: %q has an invalid segment %q", ErrInvalidAccount, string(id), p)
		}
	}
	return nil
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
