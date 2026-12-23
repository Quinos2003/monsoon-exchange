package main

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ws"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

func domainAsset(s string) domain.Asset { return domain.Asset(s) }

type testClient struct {
	t    *testing.T
	conn *websocket.Conn
	ctx  context.Context
}

func dial(t *testing.T, srv *httptest.Server) *testClient {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return &testClient{t: t, conn: conn, ctx: ctx}
}

func (c *testClient) send(v any) {
	c.t.Helper()
	if err := wsjson.Write(c.ctx, c.conn, v); err != nil {
		c.t.Fatal(err)
	}
}

// next reads messages until one of type typ arrives, returning it decoded
// as a generic map.
func (c *testClient) next(typ string) map[string]any {
	c.t.Helper()
	for {
		var m map[string]any
		if err := wsjson.Read(c.ctx, c.conn, &m); err != nil {
			c.t.Fatalf("waiting for %s: %v", typ, err)
		}
		if m["type"] == typ {
			return m
		}
	}
}

func newServer(t *testing.T) (*httptest.Server, *app) {
	t.Helper()
	a, err := build(context.Background(), config{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.handler)
	t.Cleanup(srv.Close)
	return srv, a
}

func TestTradeOverWebSocket(t *testing.T) {
	srv, a := newServer(t)
	asha, ravi := dial(t, srv), dial(t, srv)

	asha.send(ws.Inbound{Type: "place", ReqID: "0", Good: "RICE"})
	if e := asha.next(ws.TypeError); e["code"] != ws.CodeNeedHello {
		t.Fatalf("got %v", e)
	}

	asha.send(ws.Inbound{Type: "hello", Player: "asha"})
	if w := asha.next(ws.TypeWelcome); w["port"] != Port {
		t.Fatalf("welcome %v", w)
	}
	bal := asha.next(ws.TypeBalances)
	if bal["spendable"].(map[string]any)["COIN"].(float64) != float64(startingCoins) {
		t.Fatalf("balances %v", bal)
	}
	ravi.send(ws.Inbound{Type: "hello", Player: "ravi"})
	ravi.next(ws.TypeWelcome)

	asha.send(ws.Inbound{Type: "place", ReqID: "1", Good: "RICE", COID: "s1", Side: "sell", OrderType: "limit", Price: 1200, Qty: 5})
	ack := asha.next(ws.TypeAck)
	if ack["reqId"] != "1" || len(ack["events"].([]any)) != 2 {
		t.Fatalf("ack %v", ack)
	}
	// ravi sees the ask appear.
	for {
		b := ravi.next(ws.TypeBook)
		if asks := b["asks"].([]any); b["good"] == "RICE" && len(asks) == 1 {
			break
		}
	}

	ravi.send(ws.Inbound{Type: "place", ReqID: "2", Good: "RICE", COID: "b1", Side: "buy", OrderType: "limit", Price: 1300, Qty: 3})
	tr := ravi.next(ws.TypeTrade)
	if tr["price"].(float64) != 1200 || tr["qty"].(float64) != 3 || tr["side"] != "buy" {
		t.Fatalf("trade %v", tr)
	}
	asha.next(ws.TypeTrade)
	// asha's balances update: +3600 coin, 2 rice still held.
	for {
		b := asha.next(ws.TypeBalances)
		if b["spendable"].(map[string]any)["COIN"].(float64) == float64(startingCoins+3600) {
			if b["held"].(map[string]any)["RICE"].(float64) != 2 {
				t.Fatalf("held %v", b)
			}
			break
		}
	}

	ravi.send(ws.Inbound{Type: "place", ReqID: "3", Good: "RICE", COID: "big", Side: "buy", OrderType: "limit", Price: 1_000_000, Qty: 1000})
	if e := ravi.next(ws.TypeError); e["code"] != ws.CodeFunds || e["reqId"] != "3" {
		t.Fatalf("got %v", e)
	}
	ravi.send(ws.Inbound{Type: "launch", ReqID: "4"})
	if e := ravi.next(ws.TypeError); e["code"] != ws.CodeBadRequest {
		t.Fatalf("got %v", e)
	}
	if err := a.ledger.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestReplayIsNotRebroadcast(t *testing.T) {
	srv, _ := newServer(t)
	asha := dial(t, srv)
	asha.send(ws.Inbound{Type: "hello", Player: "asha"})
	asha.next(ws.TypeWelcome)
	order := ws.Inbound{Type: "place", ReqID: "1", Good: "SALT", COID: "x", Side: "buy", OrderType: "limit", Price: 100, Qty: 1}
	asha.send(order)
	asha.next(ws.TypeAck)
	asha.next(ws.TypeBook)
	order.ReqID = "2"
	asha.send(order)
	ack := asha.next(ws.TypeAck)
	if ev := ack["events"].([]any)[0].(map[string]any); ev["replayed"] != true {
		t.Fatalf("ack %v", ack)
	}
	// The next message must answer request 3, not a rebroadcast book.
	asha.send(ws.Inbound{Type: "cancel", ReqID: "3", Good: "SALT", OrderID: 999})
	var m map[string]any
	if err := wsjson.Read(asha.ctx, asha.conn, &m); err != nil || m["type"] != ws.TypeAck || m["reqId"] != "3" {
		t.Fatalf("got %v, %v", m, err)
	}
}

func TestHealthz(t *testing.T) {
	srv, _ := newServer(t)
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz %v %v", resp, err)
	}
}

func TestBotsProvideLiquidity(t *testing.T) {
	srv, a := newServer(t)
	watcher := dial(t, srv)
	watcher.send(ws.Inbound{Type: "hello", Player: "watcher"})
	watcher.next(ws.TypeWelcome)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		for _, b := range a.bots {
			if err := b.Step(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []string{"RICE", "INDIGO"} {
		bids, asks, err := a.exchange.Depth(domainAsset(g), 0)
		if err != nil || len(bids) == 0 || len(asks) == 0 {
			t.Fatalf("%s depth %v %v %v", g, bids, asks, err)
		}
		if bids[0].Price >= asks[0].Price {
			t.Fatalf("%s crossed", g)
		}
	}
	// Bot orders reach connected clients through the publishing market.
	for {
		b := watcher.next(ws.TypeBook)
		if len(b["bids"].([]any)) > 0 {
			break
		}
	}
	if err := a.ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}
