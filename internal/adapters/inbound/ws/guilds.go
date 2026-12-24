package ws

import (
	"context"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// GuildService is the guilds use case as the gateway uses it.
type GuildService interface {
	Create(ctx context.Context, guild, founder string) error
	Join(ctx context.Context, guild, player string) error
	Leave(ctx context.Context, player string) error
	GuildOf(ctx context.Context, player string) (string, error)
	Members(ctx context.Context, guild string) ([]string, error)
	Claim(ctx context.Context, player, port string, stake int64) (domain.Control, error)
	SetTax(ctx context.Context, player, port string, bps int64) (domain.Control, error)
	Controls() []domain.Control
}

// AttachGuilds enables guild commands and realm messages. tick reports the
// current world tick, for the season. Call before serving.
func (g *Gateway) AttachGuilds(s GuildService, tick func() int64) {
	g.guilds, g.tick = s, tick
}

// realm builds the current realm message.
func (g *Gateway) realm() Realm {
	season, start := domain.SeasonAt(g.tick())
	msg := Realm{Type: TypeRealm, Season: season.String(), SeasonEnds: start + domain.SeasonTicks,
		SeaOpen: season.SeaOpen(), Controls: []PortControl{}}
	for _, c := range g.guilds.Controls() {
		msg.Controls = append(msg.Controls, PortControl{Port: c.Port, Guild: c.Guild, Stake: c.Stake, TaxBps: c.TaxBps})
	}
	return msg
}

// PublishRealm sends the realm to every client: on a season change and
// after port control changes.
func (g *Gateway) PublishRealm() {
	if g.guilds == nil {
		return
	}
	msg := g.realm()
	g.mu.Lock()
	defer g.mu.Unlock()
	for c := range g.clients {
		g.enqueueLocked(c, msg)
	}
}

// greetGuild sends the realm and the player's guild after welcome.
func (g *Gateway) greetGuild(ctx context.Context, c *client) {
	if g.guilds == nil {
		return
	}
	g.enqueue(c, g.realm())
	g.sendGuild(ctx, c, "")
}

func (g *Gateway) sendGuild(ctx context.Context, c *client, reqID string) {
	guild, err := g.guilds.GuildOf(ctx, c.player)
	if err != nil {
		g.fail(c, reqID, CodeInternal, err)
		return
	}
	msg := GuildMsg{Type: TypeGuild, ReqID: reqID, Guild: guild, Members: []string{}}
	if guild != "" {
		if msg.Members, err = g.guilds.Members(ctx, guild); err != nil {
			g.fail(c, reqID, CodeInternal, err)
			return
		}
	}
	g.enqueue(c, msg)
}

func (g *Gateway) guild(ctx context.Context, c *client, in Inbound) {
	if g.guilds == nil {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	var err error
	switch in.Type {
	case "guild-create":
		err = g.guilds.Create(ctx, in.Guild, c.player)
	case "guild-join":
		err = g.guilds.Join(ctx, in.Guild, c.player)
	case "guild-leave":
		err = g.guilds.Leave(ctx, c.player)
	case "claim", "tax":
		port, _, ok := g.market(in.Port)
		if !ok {
			g.fail(c, in.ReqID, CodeUnknownPort, nil)
			return
		}
		// pubMu orders the stake's balance change with market publishes.
		g.pubMu.Lock()
		if in.Type == "claim" {
			_, err = g.guilds.Claim(ctx, c.player, port, in.Stake)
			if err == nil {
				g.sendPortBalances(ctx, port, c.player)
			}
		} else {
			_, err = g.guilds.SetTax(ctx, c.player, port, in.Bps)
		}
		g.pubMu.Unlock()
		if err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		g.PublishRealm()
		return
	}
	if err != nil {
		g.fail(c, in.ReqID, errorCode(err), err)
		return
	}
	g.sendGuild(ctx, c, in.ReqID)
}
