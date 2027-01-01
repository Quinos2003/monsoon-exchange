package ws

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

type fakeWorld struct {
	err  error
	trip domain.Trip
	got  map[domain.Asset]int64
}

func (fakeWorld) Map() domain.World { return domain.Coast() }
func (fakeWorld) Now() int64        { return 77 }
func (f *fakeWorld) Dispatch(_ context.Context, tick int64, owner, from, to string, cargo map[domain.Asset]int64, escorts int64) (domain.Trip, error) {
	f.got = cargo
	if f.err != nil && !errors.Is(f.err, service.ErrLoadPending) {
		return domain.Trip{}, f.err
	}
	route, err := domain.Coast().RouteBetween(from, to)
	if err != nil {
		return domain.Trip{}, err
	}
	f.trip = domain.Trip{Caravan: "c1", Owner: owner, Route: route, Depart: tick, Speed: 10, Cargo: cargo, Escorts: escorts}
	return f.trip, f.err // a pending load still returns the stored trip
}

func worldGateway(t *testing.T, w *fakeWorld) *Gateway {
	g, _ := newTestGateway(&fakeMarket{})
	g.AttachWorld(w)
	return g
}

func TestHelloSendsMapAndDispatchLoads(t *testing.T) {
	w := &fakeWorld{}
	g := worldGateway(t, w)
	c := newClient(g, "10.0.0.1")
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "asha"})
	msgs := drain(c)
	if got := types(msgs); got != "[ws.Welcome ws.World ws.Balances ws.Book]" {
		t.Fatalf("hello got %s", got)
	}
	if m := msgs[1].(World); len(m.Ports) != 5 || len(m.Routes) != 6 || m.TicksPerSecond != 20 {
		t.Fatalf("map %+v", m)
	}
	g.handle(context.Background(), c, Inbound{Type: "dispatch", ReqID: "9", From: "kaveri", To: "saltmere", Cargo: map[string]int64{"RICE": 4}})
	out := drain(c)
	if got := types(out); got != "[ws.Dispatched ws.Balances]" {
		t.Fatalf("dispatch got %s", got)
	}
	d := out[0].(Dispatched)
	if d.ReqID != "9" || d.Caravan != "c1" || d.Depart != 77 || d.Arrive != w.trip.ArrivalTick() || w.got[domain.Rice] != 4 {
		t.Fatalf("dispatched %+v", d)
	}
	for err, code := range map[error]string{
		service.ErrUnknownPort:      CodeUnknownPort,
		domain.ErrNoRoute:           CodeNoRoute,
		domain.ErrInvalidTrip:       CodeBadCargo,
		domain.ErrInsufficientFunds: CodeFunds,
		errors.New("disk on fire"):  CodeInternal,
	} {
		w.err = err
		g.handle(context.Background(), c, Inbound{Type: "dispatch", ReqID: "1", From: "kaveri", To: "saltmere"})
		if e := lastError(t, c); e.Code != code {
			t.Errorf("%v: got %+v", err, e)
		}
	}
}

func TestWorldCommandsNeedAWorld(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{})
	c, _ := register(t, g, "asha")
	for _, typ := range []string{"dispatch", "watch"} {
		g.handle(context.Background(), c, Inbound{Type: typ, ReqID: "1"})
		if e := lastError(t, c); e.Code != CodeBadRequest {
			t.Fatalf("%s: %+v", typ, e)
		}
	}
}

func TestFramesFollowInterest(t *testing.T) {
	g := worldGateway(t, &fakeWorld{})
	coast := domain.Coast()
	near := newClient(g, "10.0.0.1")
	far := newClient(g, "10.0.0.2")
	g.handle(context.Background(), near, Inbound{Type: "hello", Player: "asha"})
	g.handle(context.Background(), far, Inbound{Type: "hello", Player: "ravi"})
	drain(near)
	drain(far)
	// ravi looks at the far east of the map.
	g.handle(context.Background(), far, Inbound{Type: "watch", X: 190_000, Y: 10_000})
	g.handle(context.Background(), far, Inbound{Type: "watch", X: -1, Y: 0})
	if e := lastError(t, far); e.Code != CodeBadRequest {
		t.Fatalf("off-map watch: %+v", e)
	}
	kaveri, _ := coast.Port("kaveri")
	zone := coast.ZoneOf(kaveri.Pos)
	route, _ := coast.RouteBetween("kaveri", "saltmere")
	trip := domain.Trip{Caravan: "c1", Owner: "asha", Route: route, Speed: 10, Cargo: map[domain.Asset]int64{domain.Rice: 4}}
	g.PublishFrame(context.Background(), service.Frame{Tick: 5, Zones: map[domain.ZoneID][]service.CaravanView{
		zone: {{Caravan: "c1", Owner: "asha", From: "kaveri", To: "saltmere", Pos: kaveri.Pos}},
	}, Arrivals: []domain.Trip{trip}})
	nm := drain(near)
	// No Balances: this gateway has no saltmere market.
	if got := types(nm); got != "[ws.Caravans ws.Arrival]" {
		t.Fatalf("near got %s", got)
	}
	if cs := nm[0].(Caravans); cs.Tick != 5 || len(cs.Caravans) != 1 || cs.Caravans[0].Pos.X != kaveri.Pos.X {
		t.Fatalf("near caravans %+v", cs)
	}
	if a := nm[1].(Arrival); a.To != "saltmere" || a.Cargo["RICE"] != 4 {
		t.Fatalf("arrival %+v", a)
	}
	fm := drain(far)
	if got := types(fm); got != "[ws.Caravans]" || len(fm[0].(Caravans).Caravans) != 0 || len(fm[0].(Caravans).Zones) == 0 {
		t.Fatalf("far got %s %+v", got, fm)
	}
}

// TestDispatchLoadPendingTellsTheCaravan: a load still being retried is not
// reported as a failure (the player would dispatch again and ship twice);
// the player gets the caravan id marked pending.
func TestDispatchLoadPendingTellsTheCaravan(t *testing.T) {
	w := &fakeWorld{err: fmt.Errorf("%w: %w", service.ErrLoadPending, errors.New("ledger blip"))}
	g := worldGateway(t, w)
	c := newClient(g, "10.0.0.1")
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "asha"})
	drain(c)
	g.handle(context.Background(), c, Inbound{Type: "dispatch", ReqID: "9", From: "kaveri", To: "saltmere", Cargo: map[string]int64{"RICE": 5}})
	var got *Dispatched
	for _, m := range drain(c) {
		if d, ok := m.(Dispatched); ok {
			got = &d
		}
		if e, ok := m.(Error); ok {
			t.Fatalf("pending load reported as error %+v", e)
		}
	}
	if got == nil || got.Caravan != "c1" || !got.Pending || got.ReqID != "9" {
		t.Fatalf("dispatched %+v", got)
	}
}

func (f *fakeWorld) RaiseBand(_ context.Context, owner, port string) (domain.Band, error) {
	if f.err != nil {
		return domain.Band{}, f.err
	}
	p, _ := domain.Coast().Port(port)
	return domain.Band{ID: "band", Owner: owner, Pos: p.Pos, Target: p.Pos}, nil
}

func (f *fakeWorld) Steer(_ context.Context, owner string, to domain.Point) (domain.Band, error) {
	return domain.Band{ID: "band", Owner: owner, Target: to}, f.err
}

func (f *fakeWorld) Attack(_ context.Context, tick int64, owner, caravan string) (service.RaidResult, error) {
	if f.err != nil {
		return service.RaidResult{}, f.err
	}
	return service.RaidResult{Victim: "asha", Hit: true, Roll: 3, Loot: map[domain.Asset]int64{domain.Rice: 5}, ReadyAt: tick + 20}, nil
}

func (f *fakeWorld) Dock(_ context.Context, _ int64, _ string) (string, map[domain.Asset]int64, error) {
	return "kaveri", map[domain.Asset]int64{domain.Rice: 5}, f.err
}

func TestRaidCommands(t *testing.T) {
	w := &fakeWorld{}
	g := worldGateway(t, w)
	asha, _ := register(t, g, "asha")
	ravi, _ := register(t, g, "ravi")
	drain(asha)
	ctx := context.Background()
	g.handle(ctx, ravi, Inbound{Type: "raise", ReqID: "1"})
	if b := drain(ravi); types(b) != "[ws.BandMsg]" || b[0].(BandMsg).Owner != "ravi" {
		t.Fatalf("raise %s", types(b))
	}
	g.handle(ctx, ravi, Inbound{Type: "raise", ReqID: "1", Port: "atlantis"})
	if e := lastError(t, ravi); e.Code != CodeUnknownPort {
		t.Fatalf("got %+v", e)
	}
	g.handle(ctx, ravi, Inbound{Type: "steer", ReqID: "2", X: 5, Y: 6})
	if b := drain(ravi); b[0].(BandMsg).Target != (WorldPoint{5, 6}) {
		t.Fatalf("steer %+v", b)
	}
	g.handle(ctx, ravi, Inbound{Type: "attack", ReqID: "3", Caravan: "c9"})
	r := drain(ravi)
	if got := types(r); got != "[ws.Raid]" || !r[0].(Raid).Hit || r[0].(Raid).Loot["RICE"] != 5 || r[0].(Raid).ReadyAt != 97 {
		t.Fatalf("raid %s %+v", got, r)
	}
	if v := drain(asha); types(v) != "[ws.Raided]" || v[0].(Raided).By != "ravi" || v[0].(Raided).Caravan != "c9" {
		t.Fatalf("victim got %s", types(v))
	}
	g.handle(ctx, ravi, Inbound{Type: "dock", ReqID: "4"})
	if d := drain(ravi); types(d) != "[ws.Docked ws.Balances]" || d[0].(Docked).Cargo["RICE"] != 5 {
		t.Fatalf("dock %s", types(d))
	}
	for err, code := range map[error]string{
		service.ErrNoBand: CodeNoBand, service.ErrBandExists: CodeBandExists, service.ErrNotReady: CodeNotReady,
		service.ErrOutOfRange: CodeOutOfRange, service.ErrUnknownCaravan: CodeUnknownCaravan,
		service.ErrOwnCaravan: CodeOwnCaravan, service.ErrNotAtPort: CodeNotAtPort, domain.ErrInvalidBand: CodeBadRequest,
		service.ErrAlreadyRaided: CodeAlreadyRaided,
	} {
		w.err = err
		g.handle(ctx, ravi, Inbound{Type: "attack", ReqID: "5", Caravan: "c9"})
		if e := lastError(t, ravi); e.Code != code || codeMessages[code] == "" {
			t.Errorf("%v: %+v", err, e)
		}
	}
}
