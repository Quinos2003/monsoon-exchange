package ws

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

type fakeMarket struct {
	evs []domain.Event
	err error
}

func (f *fakeMarket) Port() string { return "kaveri" }
func (f *fakeMarket) Place(context.Context, domain.Asset, domain.PlaceOrder) ([]domain.Event, error) {
	return f.evs, f.err
}
func (f *fakeMarket) Cancel(context.Context, domain.Asset, domain.CancelOrder) ([]domain.Event, error) {
	return f.evs, f.err
}
func (f *fakeMarket) Depth(domain.Asset, int) (bids, asks []domain.DepthLevel, err error) {
	return []domain.DepthLevel{{Price: 10, Qty: 1, Orders: 1}}, nil, nil
}

type fakeAccounts struct{}

func (fakeAccounts) AccountBalances(context.Context, domain.AccountID) (map[domain.Asset]int64, error) {
	return map[domain.Asset]int64{domain.Coin: 5}, nil
}

type fakeFaucet struct{}

func (fakeFaucet) Grant(_ context.Context, p string) error {
	if !domain.ValidName(p) {
		return domain.ErrInvalidAccount
	}
	return nil
}

func newTestGateway(m *fakeMarket) *Gateway {
	return New(m, fakeAccounts{}, fakeFaucet{}, []domain.Asset{domain.Rice}, Config{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func drain(c *client) []any {
	var out []any
	for {
		select {
		case m := <-c.send:
			out = append(out, m)
		default:
			return out
		}
	}
}

func types(msgs []any) string {
	var s []string
	for _, m := range msgs {
		s = append(s, fmt.Sprintf("%T", m))
	}
	return fmt.Sprint(s)
}

func greeted(t *testing.T, g *Gateway, name string) *client {
	t.Helper()
	c := &client{send: make(chan any, sendBuffer)}
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: name})
	if got := types(drain(c)); got != "[ws.Welcome ws.Balances ws.Book]" {
		t.Fatalf("hello produced %s", got)
	}
	return c
}

func TestHelloRequiredAndValidated(t *testing.T) {
	g := newTestGateway(&fakeMarket{})
	c := &client{send: make(chan any, sendBuffer)}
	g.handle(context.Background(), c, Inbound{Type: "place", ReqID: "1"})
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "Bad Name"})
	msgs := drain(c)
	if len(msgs) != 2 || msgs[0].(Error).Code != CodeNeedHello || msgs[1].(Error).Code != CodeInvalidAccount {
		t.Fatalf("got %+v", msgs)
	}
	greeted(t, g, "asha")
}

func TestReplayIsAckedButNotPublished(t *testing.T) {
	m := &fakeMarket{evs: []domain.Event{{Seq: 3, Kind: domain.EvAccepted, Replayed: true}}}
	g := newTestGateway(m)
	asha, ravi := greeted(t, g, "asha"), greeted(t, g, "ravi")
	g.handle(context.Background(), asha, Inbound{Type: "place", ReqID: "7"})
	if got := types(drain(asha)); got != "[ws.Ack]" {
		t.Fatalf("asha got %s", got)
	}
	if got := drain(ravi); len(got) != 0 {
		t.Fatalf("replay published to ravi: %s", types(got))
	}
}

func TestTradePublishedToAllAndBalancesToParties(t *testing.T) {
	m := &fakeMarket{evs: []domain.Event{
		{Seq: 1, Kind: domain.EvAccepted, Player: "asha"},
		{Seq: 2, Kind: domain.EvTrade, Player: "asha", Maker: "ravi", Side: domain.Buy, Price: 10, Qty: 1},
	}}
	g := newTestGateway(m)
	asha, ravi, meera := greeted(t, g, "asha"), greeted(t, g, "ravi"), greeted(t, g, "meera")
	g.handle(context.Background(), asha, Inbound{Type: "place", ReqID: "1"})
	if got := types(drain(asha)); got != "[ws.Ack ws.Trade ws.Book ws.Balances]" {
		t.Fatalf("asha got %s", got)
	}
	if got := types(drain(ravi)); got != "[ws.Trade ws.Book ws.Balances]" {
		t.Fatalf("ravi got %s", got)
	}
	if got := types(drain(meera)); got != "[ws.Trade ws.Book]" {
		t.Fatalf("meera got %s", got)
	}
}

func TestErrorCodes(t *testing.T) {
	cases := map[error]string{
		domain.ErrInsufficientFunds:   CodeFunds,
		domain.ErrIdempotencyConflict: CodeConflict,
		service.ErrUnknownGood:        CodeUnknownGood,
		service.ErrHalted:             CodeHalted,
		errors.New("boom"):            CodeInternal,
	}
	for err, want := range cases {
		m := &fakeMarket{err: fmt.Errorf("wrapped: %w", err)}
		g := newTestGateway(m)
		c := greeted(t, g, "asha")
		g.handle(context.Background(), c, Inbound{Type: "cancel", ReqID: "9"})
		msgs := drain(c)
		if len(msgs) != 1 || msgs[0].(Error).Code != want || msgs[0].(Error).ReqID != "9" {
			t.Errorf("%v: got %+v", err, msgs)
		}
		if want == CodeInternal && msgs[0].(Error).Message != "internal error" {
			t.Errorf("internal error leaked detail: %q", msgs[0].(Error).Message)
		}
	}
}

func TestSlowClientIsDropped(t *testing.T) {
	g := newTestGateway(&fakeMarket{})
	c := greeted(t, g, "asha")
	for i := 0; i <= sendBuffer; i++ {
		g.enqueue(c, Error{Type: TypeError})
	}
	g.mu.Lock()
	_, still := g.clients[c]
	g.mu.Unlock()
	if still || c.send != nil {
		t.Fatal("slow client kept")
	}
	g.enqueue(c, Error{Type: TypeError}) // must not panic on the closed queue
}
