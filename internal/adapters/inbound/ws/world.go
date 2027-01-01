package ws

import (
	"context"
	"errors"
	"sort"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// WorldService is the world as the gateway uses it.
type WorldService interface {
	Map() domain.World
	Now() int64
	Dispatch(ctx context.Context, tick int64, owner, from, to string, cargo map[domain.Asset]int64, escorts int64) (domain.Trip, error)
	RaiseBand(ctx context.Context, owner, port string) (domain.Band, error)
	Steer(ctx context.Context, owner string, target domain.Point) (domain.Band, error)
	Attack(ctx context.Context, tick int64, owner, caravan string) (service.RaidResult, error)
	Dock(ctx context.Context, tick int64, owner string) (string, map[domain.Asset]int64, error)
}

// AttachWorld enables caravans: the map is sent after welcome, clients may
// dispatch and watch, and PublishFrame fans out world ticks. Call it before
// serving.
func (g *Gateway) AttachWorld(w WorldService) { g.world = w }

func worldMessage(w domain.World) World {
	msg := World{Type: TypeWorld, Width: w.Width, Height: w.Height, ZoneSize: w.ZoneSize, TicksPerSecond: domain.TicksPerSecond}
	for _, p := range w.Ports {
		msg.Ports = append(msg.Ports, WorldPort{Name: p.Name, Pos: WorldPoint{p.Pos.X, p.Pos.Y}})
	}
	for _, r := range w.Routes {
		route := WorldRoute{From: r.From, To: r.To, Sea: r.Sea}
		for _, q := range r.Path {
			route.Path = append(route.Path, WorldPoint{q.X, q.Y})
		}
		msg.Routes = append(msg.Routes, route)
	}
	return msg
}

// greetWorld sends the map and starts the client watching its home port.
func (g *Gateway) greetWorld(c *client) {
	if g.world == nil {
		return
	}
	m := g.world.Map()
	home, _ := m.Port(g.ports[0])
	g.mu.Lock()
	c.interest = m.Interest(m.ZoneOf(home.Pos))
	g.mu.Unlock()
	g.enqueue(c, worldMessage(m))
}

func (g *Gateway) watch(c *client, in Inbound) {
	if g.world == nil {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	m := g.world.Map()
	p := domain.Point{X: in.X, Y: in.Y}
	if !m.Contains(p) {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	g.mu.Lock()
	c.interest = m.Interest(m.ZoneOf(p))
	g.mu.Unlock()
}

func (g *Gateway) dispatch(ctx context.Context, c *client, in Inbound) {
	if g.world == nil {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	cargo := map[domain.Asset]int64{}
	for a, n := range in.Cargo {
		cargo[domain.Asset(a)] = n
	}
	// pubMu orders this cargo move's balances with market publishes.
	g.pubMu.Lock()
	defer g.pubMu.Unlock()
	trip, err := g.world.Dispatch(ctx, g.world.Now(), c.player, in.From, in.To, cargo, in.Escorts)
	pending := errors.Is(err, service.ErrLoadPending) && trip.Caravan != ""
	if err != nil && !pending {
		g.fail(c, in.ReqID, errorCode(err), err)
		return
	}
	if pending {
		// The caravan exists and its load is being retried: tell the player
		// its id so they follow it instead of dispatching again.
		g.log.Warn("dispatch load pending", "player", c.player, "caravan", trip.Caravan, "err", err)
	}
	g.enqueue(c, Dispatched{Type: TypeDispatched, ReqID: in.ReqID, Caravan: trip.Caravan, From: trip.Route.From,
		To: trip.Route.To, Depart: trip.Depart, Arrive: trip.ArrivalTick(), Pending: pending})
	if _, ok := g.markets[trip.Route.From]; ok {
		g.sendPortBalances(ctx, trip.Route.From, c.player)
	}
}

func toCaravan(v service.CaravanView) Caravan {
	return Caravan{Caravan: v.Caravan, Owner: v.Owner, From: v.From, To: v.To,
		Pos: WorldPoint{v.Pos.X, v.Pos.Y}, Travelled: v.Travelled, Length: v.Length}
}

// PublishFrame sends each client the caravans in the zones it watches, and
// each arrival's owner the arrival and fresh balances at the destination.
func (g *Gateway) PublishFrame(ctx context.Context, f service.Frame) {
	zones := map[domain.ZoneID][]Caravan{}
	for id, vs := range f.Zones {
		for _, v := range vs {
			zones[id] = append(zones[id], toCaravan(v))
		}
	}
	bands := map[domain.ZoneID][]BandMsg{}
	for id, bs := range f.Bands {
		for _, b := range bs {
			bands[id] = append(bands[id], BandMsg{Owner: b.Owner, Pos: WorldPoint{b.Pos.X, b.Pos.Y}, Target: WorldPoint{b.Target.X, b.Target.Y}})
		}
	}
	g.mu.Lock()
	for c := range g.clients {
		if len(c.interest) == 0 {
			continue
		}
		msg := Caravans{Type: TypeCaravans, Tick: f.Tick, Caravans: []Caravan{}, Bands: []BandMsg{}}
		for _, z := range c.interest {
			msg.Zones = append(msg.Zones, z.String())
			msg.Caravans = append(msg.Caravans, zones[z]...)
			msg.Bands = append(msg.Bands, bands[z]...)
		}
		sort.Slice(msg.Caravans, func(i, j int) bool { return msg.Caravans[i].Caravan < msg.Caravans[j].Caravan })
		g.enqueueLocked(c, msg)
	}
	g.mu.Unlock()
	if len(f.Arrivals) == 0 {
		return
	}
	g.pubMu.Lock()
	defer g.pubMu.Unlock()
	for _, t := range f.Arrivals {
		msg := Arrival{Type: TypeArrival, Caravan: t.Caravan, To: t.Route.To, Cargo: map[string]int64{}}
		for a, n := range t.Cargo {
			msg.Cargo[string(a)] = n
		}
		g.mu.Lock()
		for c := range g.clients {
			if c.player == t.Owner {
				g.enqueueLocked(c, msg)
			}
		}
		g.mu.Unlock()
		if _, ok := g.markets[t.Route.To]; ok {
			g.sendPortBalances(ctx, t.Route.To, t.Owner)
		}
	}
}

func cargoJSON(m map[domain.Asset]int64) map[string]int64 {
	out := map[string]int64{}
	for a, n := range m {
		out[string(a)] = n
	}
	return out
}

func bandMsg(b domain.Band) BandMsg {
	return BandMsg{Type: TypeBand, Owner: b.Owner, Pos: WorldPoint{b.Pos.X, b.Pos.Y},
		Target: WorldPoint{b.Target.X, b.Target.Y}, ReadyAt: b.ReadyAt}
}

// raid handles raise, steer, attack and dock.
func (g *Gateway) raid(ctx context.Context, c *client, in Inbound) {
	if g.world == nil {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	switch in.Type {
	case "raise":
		port, _, ok := g.market(in.Port)
		if !ok {
			g.fail(c, in.ReqID, CodeUnknownPort, nil)
			return
		}
		b, err := g.world.RaiseBand(ctx, c.player, port)
		if err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		g.enqueue(c, bandMsg(b))
	case "steer":
		b, err := g.world.Steer(ctx, c.player, domain.Point{X: in.X, Y: in.Y})
		if err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		g.enqueue(c, bandMsg(b))
	case "attack":
		res, err := g.world.Attack(ctx, g.world.Now(), c.player, in.Caravan)
		if err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		g.enqueue(c, Raid{Type: TypeRaid, ReqID: in.ReqID, Caravan: in.Caravan, Hit: res.Hit,
			Loot: cargoJSON(res.Loot), ReadyAt: res.ReadyAt})
		if res.Hit && len(res.Loot) > 0 {
			g.notifyRaided(res.Victim, in.Caravan, c.player, res.Loot)
		}
	case "dock":
		// pubMu orders the new balances with market publishes.
		g.pubMu.Lock()
		defer g.pubMu.Unlock()
		port, cargo, err := g.world.Dock(ctx, g.world.Now(), c.player)
		if err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		g.enqueue(c, Docked{Type: TypeDocked, ReqID: in.ReqID, Port: port, Cargo: cargoJSON(cargo)})
		if _, ok := g.markets[port]; ok {
			g.sendPortBalances(ctx, port, c.player)
		}
	}
}

// notifyRaided tells owner that caravan lost loot to raider.
func (g *Gateway) notifyRaided(owner, caravan, raider string, loot map[domain.Asset]int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	msg := Raided{Type: TypeRaided, Caravan: caravan, By: raider, Loot: cargoJSON(loot)}
	for c := range g.clients {
		if c.player == owner {
			g.enqueueLocked(c, msg)
		}
	}
}
