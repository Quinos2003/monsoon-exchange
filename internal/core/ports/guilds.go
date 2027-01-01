package ports

import (
	"context"
	"errors"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// Guild store errors.
var (
	ErrGuildExists  = errors.New("guild name taken")
	ErrUnknownGuild = errors.New("no such guild")
	ErrInGuild      = errors.New("already in a guild")
	ErrNotInGuild   = errors.New("not in a guild")
	ErrGuildFull    = errors.New("guild is full")
	ErrControlMoved = errors.New("port control changed")
)

// GuildStore persists guilds, membership (one guild per player) and port
// control.
type GuildStore interface {
	// Create makes a guild with founder as its first member.
	Create(ctx context.Context, guild, founder string) error
	// Join adds player to guild if it has fewer than max members.
	Join(ctx context.Context, guild, player string, max int) error
	// Leave removes player from their guild.
	Leave(ctx context.Context, player string) error
	// GuildOf returns player's guild, or "" if none.
	GuildOf(ctx context.Context, player string) (string, error)
	// Members lists a guild's members, sorted.
	Members(ctx context.Context, guild string) ([]string, error)
	// SetControl records c as port c.Port's control if the port's current
	// stake is prevStake (0 for a free port); otherwise ErrControlMoved.
	// Comparing the stake alone is enough only because every successful
	// claim raises it (domain.Control.MinChallenge is above the current
	// stake); keep that true if the challenge rule changes.
	SetControl(ctx context.Context, c domain.Control, prevStake int64) error
	// Controls lists every controlled port.
	Controls(ctx context.Context) ([]domain.Control, error)
}

// TaxPolicy gives a port's current trade tax in basis points.
type TaxPolicy interface {
	TaxBps(port string) int64
}
