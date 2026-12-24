package memory

import (
	"context"
	"sort"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// GuildStore keeps guilds and port control in memory.
type GuildStore struct {
	mu       sync.Mutex
	guilds   map[string]bool
	of       map[string]string
	controls map[string]domain.Control
}

var _ ports.GuildStore = (*GuildStore)(nil)

func (s *GuildStore) init() {
	if s.guilds == nil {
		s.guilds, s.of, s.controls = map[string]bool{}, map[string]string{}, map[string]domain.Control{}
	}
}

// Create implements ports.GuildStore.
func (s *GuildStore) Create(_ context.Context, guild, founder string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if s.guilds[guild] {
		return ports.ErrGuildExists
	}
	if s.of[founder] != "" {
		return ports.ErrInGuild
	}
	s.guilds[guild], s.of[founder] = true, guild
	return nil
}

// Join implements ports.GuildStore.
func (s *GuildStore) Join(_ context.Context, guild, player string, max int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if !s.guilds[guild] {
		return ports.ErrUnknownGuild
	}
	if s.of[player] != "" {
		return ports.ErrInGuild
	}
	n := 0
	for _, g := range s.of {
		if g == guild {
			n++
		}
	}
	if n >= max {
		return ports.ErrGuildFull
	}
	s.of[player] = guild
	return nil
}

// Leave implements ports.GuildStore.
func (s *GuildStore) Leave(_ context.Context, player string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if s.of[player] == "" {
		return ports.ErrNotInGuild
	}
	delete(s.of, player)
	return nil
}

// GuildOf implements ports.GuildStore.
func (s *GuildStore) GuildOf(_ context.Context, player string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	return s.of[player], nil
}

// Members implements ports.GuildStore.
func (s *GuildStore) Members(_ context.Context, guild string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if !s.guilds[guild] {
		return nil, ports.ErrUnknownGuild
	}
	out := []string{}
	for p, g := range s.of {
		if g == guild {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// SetControl implements ports.GuildStore.
func (s *GuildStore) SetControl(_ context.Context, c domain.Control, prevStake int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.init()
	if s.controls[c.Port].Stake != prevStake {
		return ports.ErrControlMoved
	}
	s.controls[c.Port] = c
	return nil
}

// Controls implements ports.GuildStore.
func (s *GuildStore) Controls(context.Context) ([]domain.Control, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]domain.Control, 0, len(s.controls))
	for _, c := range s.controls {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Port < out[j].Port })
	return out, nil
}
