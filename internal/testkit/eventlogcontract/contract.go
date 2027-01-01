// Package eventlogcontract is the behaviour every ports.EventLog and
// ports.EventLogReader implementation must have. Adapter tests run it.
package eventlogcontract

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Log is an event log that can be read back.
type Log interface {
	ports.EventLog
	ports.EventLogReader
}

var ctx = context.Background()

// Run executes the scenarios. newLog must return an empty log.
func Run(t *testing.T, newLog func(t *testing.T) Log) {
	t.Run("RoundTripAllFields", func(t *testing.T) { roundTrip(t, newLog(t)) })
	t.Run("FiltersAndKeepsOrder", func(t *testing.T) { filters(t, newLog(t)) })
	t.Run("StoresCopies", func(t *testing.T) { copies(t, newLog(t)) })
	t.Run("RejectsMalformedRecords", func(t *testing.T) { malformed(t, newLog(t)) })
	t.Run("ClientOrderIDsExact", func(t *testing.T) { clientOrderIDs(t, newLog(t)) })
	t.Run("RandomEpochVerifies", func(t *testing.T) { randomEpoch(t, newLog(t), domain.Rice) })
	// Tampering a later good catches a verifier that stops after the first.
	t.Run("TamperedSecondGoodFails", func(t *testing.T) { randomEpoch(t, newLog(t), domain.Salt) })
}

// clientOrderIDs stores every id shape the domain accepts that a text or
// JSON store could mangle, and requires each back byte for byte. Ids the
// domain rejects (NUL, invalid UTF-8, non-ASCII) never reach a log; see
// domain.ValidClientOrderID.
func clientOrderIDs(t *testing.T, l Log) {
	var all []byte
	for c := byte(0x21); c <= 0x7e; c++ {
		all = append(all, c)
	}
	ids := []string{`\u0000`, `\\u0000`, `"`, `\`, `\"`, `<>&'`, `%00`, `${x}`,
		string(all[:domain.MaxClientOrderIDLen]), string(all[domain.MaxClientOrderIDLen:])}
	for i, id := range ids {
		if !domain.ValidClientOrderID(id) {
			t.Fatalf("test id %q is not valid in the domain", id)
		}
		p := domain.PlaceOrder{Player: "asha", ClientOrderID: id, Side: domain.Buy, Type: domain.Limit, Price: 1, Qty: 1}
		ev := domain.Event{Seq: uint64(i + 1), Kind: domain.EvAccepted, Player: "asha", ClientOrderID: id}
		if err := l.Append(ctx, ports.MarketRecord{Port: "kaveri", Epoch: 1, Good: domain.Rice, Place: &p, Events: []domain.Event{ev}}); err != nil {
			t.Fatalf("%q: %v", id, err)
		}
	}
	got, err := l.Records(ctx, "kaveri", 1, domain.Rice)
	if err != nil || len(got) != len(ids) {
		t.Fatalf("got %d records, err %v", len(got), err)
	}
	for i, id := range ids {
		if got[i].Place.ClientOrderID != id || got[i].Events[0].ClientOrderID != id {
			t.Fatalf("stored %q as %q / %q", id, got[i].Place.ClientOrderID, got[i].Events[0].ClientOrderID)
		}
	}
}

func roundTrip(t *testing.T, l Log) {
	place := domain.PlaceOrder{Player: "asha", ClientOrderID: "c1", Side: domain.Buy, Type: domain.Market,
		Price: 7, Qty: 3, Budget: 99}
	ev := domain.Event{Seq: 9, Kind: domain.EvTrade, OrderID: 4, Player: "asha", ClientOrderID: "c1",
		Side: domain.Buy, Type: domain.Market, Price: 7, Qty: 2, Reason: "r", Replayed: true, MakerOrderID: 3, Maker: "ravi"}
	if reflect.ValueOf(ev).NumField() != 13 {
		t.Fatal("domain.Event gained a field: set it above and teach the adapters to store it")
	}
	want := ports.MarketRecord{Port: "kaveri", Epoch: 2, Good: domain.Rice, Place: &place, Events: []domain.Event{ev, {Seq: 10, Kind: domain.EvCancelled}}}
	cancel := ports.MarketRecord{Port: "kaveri", Epoch: 2, Good: domain.Rice,
		Cancel: &domain.CancelOrder{Player: "ravi", OrderID: 3}, Events: []domain.Event{}}
	for _, r := range []ports.MarketRecord{want, cancel} {
		if err := l.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.Records(ctx, "kaveri", 2, domain.Rice)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !reflect.DeepEqual(got[0], want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if got[1].Place != nil || *got[1].Cancel != *cancel.Cancel || len(got[1].Events) != 0 {
		t.Fatalf("cancel record %+v", got[1])
	}
}

func filters(t *testing.T, l Log) {
	for i, k := range []struct {
		port  string
		epoch int64
		good  domain.Asset
	}{{"kaveri", 1, domain.Rice}, {"kaveri", 2, domain.Rice}, {"tapti", 1, domain.Rice}, {"kaveri", 1, domain.Salt}, {"kaveri", 1, domain.Rice}} {
		c := domain.CancelOrder{Player: "asha", OrderID: uint64(i)}
		if err := l.Append(ctx, ports.MarketRecord{Port: k.port, Epoch: k.epoch, Good: k.good, Cancel: &c}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.Records(ctx, "kaveri", 1, domain.Rice)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Cancel.OrderID != 0 || got[1].Cancel.OrderID != 4 {
		t.Fatalf("got %+v", got)
	}
	if none, err := l.Records(ctx, "godavari", 1, domain.Rice); err != nil || len(none) != 0 {
		t.Fatalf("unknown port: %v %v", none, err)
	}
}

func copies(t *testing.T, l Log) {
	cmd := domain.CancelOrder{Player: "asha", OrderID: 1}
	evs := []domain.Event{{Seq: 1, Kind: domain.EvCancelled}}
	if err := l.Append(ctx, ports.MarketRecord{Port: "kaveri", Epoch: 1, Good: domain.Rice, Cancel: &cmd, Events: evs}); err != nil {
		t.Fatal(err)
	}
	cmd.OrderID, evs[0].Seq = 99, 99
	got, _ := l.Records(ctx, "kaveri", 1, domain.Rice)
	got[0].Events[0].Seq = 77
	again, _ := l.Records(ctx, "kaveri", 1, domain.Rice)
	if again[0].Cancel.OrderID != 1 || again[0].Events[0].Seq != 1 {
		t.Fatalf("log aliased caller data: %+v", again[0])
	}
}

func malformed(t *testing.T, l Log) {
	p := domain.PlaceOrder{Player: "asha"}
	c := domain.CancelOrder{Player: "asha"}
	for _, r := range []ports.MarketRecord{{Port: "kaveri", Good: domain.Rice}, {Port: "kaveri", Good: domain.Rice, Place: &p, Cancel: &c}} {
		if err := l.Append(ctx, r); err == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	if got, _ := l.Records(ctx, "kaveri", 0, domain.Rice); len(got) != 0 {
		t.Fatalf("stored %+v", got)
	}
}

// randomEpoch drives real books with random commands, logs what they did
// as the exchange would, and checks the read-back log replays exactly and
// that one tampered record on tampered fails verification.
func randomEpoch(t *testing.T, l Log, tampered domain.Asset) {
	goods := []domain.Asset{domain.Rice, domain.Salt}
	rng := rand.New(rand.NewPCG(11, 3))
	for _, g := range goods {
		b, err := domain.NewBook("kaveri", g)
		if err != nil {
			t.Fatal(err)
		}
		var ids []uint64
		for i := range 200 {
			rec := ports.MarketRecord{Port: "kaveri", Epoch: 5, Good: g}
			player := fmt.Sprintf("p%d", rng.IntN(5))
			if len(ids) > 0 && rng.IntN(4) == 0 {
				c := domain.CancelOrder{Player: player, OrderID: ids[rng.IntN(len(ids))]}
				rec.Cancel, rec.Events = &c, b.Cancel(c)
			} else {
				p := domain.PlaceOrder{Player: player, ClientOrderID: fmt.Sprint(i), Side: domain.Side(1 + rng.IntN(2)),
					Type: domain.Limit, Price: 95 + int64(rng.IntN(10)), Qty: 1 + int64(rng.IntN(5))}
				rec.Place, rec.Events = &p, b.Place(p)
			}
			for _, e := range rec.Events {
				if e.Kind == domain.EvAccepted {
					ids = append(ids, e.OrderID)
				}
			}
			if err := l.Append(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := service.VerifyEpoch(ctx, l, "kaveri", 5, goods); err != nil {
		t.Fatal(err)
	}
	// A tampered event must fail verification.
	bad := ports.MarketRecord{Port: "kaveri", Epoch: 5, Good: tampered,
		Cancel: &domain.CancelOrder{Player: "p0", OrderID: 1 << 30}, Events: []domain.Event{{Seq: 1 << 20, Kind: domain.EvCancelled}}}
	if err := l.Append(ctx, bad); err != nil {
		t.Fatal(err)
	}
	if err := service.VerifyEpoch(ctx, l, "kaveri", 5, goods); err == nil {
		t.Fatal("tampered log verified")
	}
}
