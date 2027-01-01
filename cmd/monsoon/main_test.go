package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/bots"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ws"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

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

func newServer(t *testing.T, cfg config) (*httptest.Server, *app) {
	t.Helper()
	a, err := build(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a.handler)
	t.Cleanup(func() { a.gateway.Shutdown(); srv.Close(); a.close() })
	return srv, a
}

var withFaucet = config{faucet: true}

// register says hello as a new player and returns the secret from welcome.
func (c *testClient) register(name string) string {
	c.t.Helper()
	c.send(ws.Inbound{Type: "hello", Player: name})
	w := c.next(ws.TypeWelcome)
	secret, _ := w["secret"].(string)
	if w["port"] != Port || secret == "" {
		c.t.Fatalf("welcome %v", w)
	}
	return secret
}

func TestTradeOverWebSocket(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	asha, ravi := dial(t, srv), dial(t, srv)

	asha.send(ws.Inbound{Type: "place", ReqID: "0", Good: "RICE"})
	if e := asha.next(ws.TypeError); e["code"] != ws.CodeNeedHello {
		t.Fatalf("got %v", e)
	}

	asha.register("asha")
	bal := asha.next(ws.TypeBalances)
	if bal["spendable"].(map[string]any)["COIN"].(float64) != float64(startingCoins) {
		t.Fatalf("balances %v", bal)
	}
	ravi.register("ravi")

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
	if f := ravi.next(ws.TypeFill); f["side"] != "buy" || f["remaining"].(float64) != 0 {
		t.Fatalf("taker fill %v", f)
	}
	asha.next(ws.TypeTrade)
	if f := asha.next(ws.TypeFill); f["side"] != "sell" || f["remaining"].(float64) != 2 || f["qty"].(float64) != 3 {
		t.Fatalf("maker fill %v", f)
	}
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
	if a := ravi.next(ws.TypeAck); a["reqId"] != "3" || a["events"].([]any)[0].(map[string]any)["reason"] != "insufficient-funds" {
		t.Fatalf("got %v", a)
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
	srv, _ := newServer(t, withFaucet)
	asha := dial(t, srv)
	asha.register("asha")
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

// TestCannotHijackAName is the review probe: a second connection claiming
// a registered name must not be able to cancel that player's order.
func TestCannotHijackAName(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	victim := dial(t, srv)
	secret := victim.register("victim")
	victim.send(ws.Inbound{Type: "place", ReqID: "1", Good: "RICE", COID: "v1", Side: "sell", OrderType: "limit", Price: 1500, Qty: 4})
	ack := victim.next(ws.TypeAck)
	orderID := ack["events"].([]any)[0].(map[string]any)["orderId"].(float64)

	thief := dial(t, srv)
	thief.send(ws.Inbound{Type: "hello", Player: "victim"})
	if e := thief.next(ws.TypeError); e["code"] != ws.CodeNameTaken {
		t.Fatalf("claim got %v", e)
	}
	thief.send(ws.Inbound{Type: "hello", Player: "victim", Secret: strings.Repeat("A", len(secret))})
	if e := thief.next(ws.TypeError); e["code"] != ws.CodeBadCredentials {
		t.Fatalf("guess got %v", e)
	}
	thief.send(ws.Inbound{Type: "cancel", ReqID: "2", Good: "RICE", OrderID: uint64(orderID)})
	if e := thief.next(ws.TypeError); e["code"] != ws.CodeNeedHello {
		t.Fatalf("cancel got %v", e)
	}
	if _, asks, _ := a.exchanges[Port].Depth(domain.Rice, 1); len(asks) != 1 || asks[0].Qty != 4 {
		t.Fatalf("victim's order gone: %v", asks)
	}

	// The owner logs back in with the secret and can cancel.
	owner := dial(t, srv)
	owner.send(ws.Inbound{Type: "hello", Player: "victim", Secret: secret})
	if w := owner.next(ws.TypeWelcome); w["secret"] != nil {
		t.Fatalf("login re-issued a secret: %v", w)
	}
	owner.send(ws.Inbound{Type: "cancel", ReqID: "3", Good: "RICE", OrderID: uint64(orderID)})
	if ev := owner.next(ws.TypeAck)["events"].([]any)[0].(map[string]any); ev["kind"] != "cancelled" {
		t.Fatalf("owner cancel %v", ev)
	}
}

func TestFaucetGrantsOnceAndOnlyWhenEnabled(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	c := dial(t, srv)
	secret := c.register("asha")
	c.next(ws.TypeBalances)
	again := dial(t, srv)
	again.send(ws.Inbound{Type: "hello", Player: "asha", Secret: secret})
	again.next(ws.TypeWelcome)
	if b := again.next(ws.TypeBalances); b["spendable"].(map[string]any)["COIN"].(float64) != float64(startingCoins) {
		t.Fatalf("second login changed the purse: %v", b)
	}
	if err := a.ledger.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}

	srv, _ = newServer(t, config{})
	c = dial(t, srv)
	c.register("ravi")
	if b := c.next(ws.TypeBalances); len(b["spendable"].(map[string]any)) != 0 {
		t.Fatalf("faucet off but granted %v", b)
	}
}

func TestPlayerCap(t *testing.T) {
	srv, _ := newServer(t, config{maxPlayers: 1})
	dial(t, srv).register("asha")
	c := dial(t, srv)
	c.send(ws.Inbound{Type: "hello", Player: "ravi"})
	if e := c.next(ws.TypeError); e["code"] != ws.CodeRegistrationClosed {
		t.Fatalf("got %v", e)
	}
}

// TestConcurrentClientsSeeOneOrder runs several traders at once. Every
// client must see trades in strictly increasing sequence, and the last
// book each one holds must equal the exchange's final depth.
func TestConcurrentClientsSeeOneOrder(t *testing.T) {
	const clients, orders = 6, 25
	// All clients share 127.0.0.1, so lift the per-IP hello limit.
	cfg := withFaucet
	cfg.gateway = ws.Config{HelloRate: 100, HelloBurst: 100}
	srv, a := newServer(t, cfg)

	type result struct {
		seqs []uint64
		book map[string]any
		err  error
	}
	results := make([]result, clients)
	conns := make([]*testClient, clients)
	for i := range conns {
		conns[i] = dial(t, srv)
		conns[i].register(fmt.Sprintf("trader-%d", i))
	}
	var placed, done sync.WaitGroup
	placed.Add(clients)
	done.Add(clients)
	for i, c := range conns {
		acks := make(chan map[string]any, 1)
		go func() { // reader: everything the client is sent, until the sync ack
			defer done.Done()
			r := &results[i]
			for {
				var raw json.RawMessage
				if err := wsjson.Read(c.ctx, c.conn, &raw); err != nil {
					r.err = err
					close(acks)
					return
				}
				var m map[string]any
				_ = json.Unmarshal(raw, &m)
				switch m["type"] {
				case ws.TypeTrade:
					r.seqs = append(r.seqs, uint64(m["seq"].(float64)))
				case ws.TypeBook:
					if m["good"] == "RICE" && m["port"] == Port {
						r.book = m
					}
				case ws.TypeError:
					r.err = fmt.Errorf("error %v", m)
				case ws.TypeAck:
					if m["reqId"] == "sync" {
						return
					}
					acks <- m
				}
			}
		}()
		go func() { // writer
			defer placed.Done()
			rng := rand.New(rand.NewPCG(uint64(i), 7))
			for n := range orders {
				side := "buy"
				if rng.IntN(2) == 0 {
					side = "sell"
				}
				err := wsjson.Write(c.ctx, c.conn, ws.Inbound{Type: "place", ReqID: fmt.Sprint(n), Good: "RICE",
					COID: fmt.Sprint(n), Side: side, OrderType: "limit", Price: 1000 + int64(rng.IntN(5)), Qty: 1 + int64(rng.IntN(3))})
				if err != nil {
					return
				}
				if _, ok := <-acks; !ok {
					return
				}
			}
		}()
	}
	placed.Wait()
	// Every command has now returned. A sync request takes the publish lock
	// after all of them, so each client has its final book before the ack.
	for _, c := range conns {
		c.send(ws.Inbound{Type: "cancel", ReqID: "sync", Good: "RICE", OrderID: 1 << 40})
	}
	done.Wait()

	bids, asks, err := a.exchanges[Port].Depth(domain.Rice, 10)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(map[string]any{"bids": toLevels(bids), "asks": toLevels(asks)})
	trades := 0
	for i, r := range results {
		if r.err != nil {
			t.Fatalf("client %d: %v", i, r.err)
		}
		for j := 1; j < len(r.seqs); j++ {
			if r.seqs[j] <= r.seqs[j-1] {
				t.Fatalf("client %d saw seq %d after %d", i, r.seqs[j], r.seqs[j-1])
			}
		}
		if i > 0 && len(r.seqs) != trades {
			t.Fatalf("client %d saw %d trades, client 0 saw %d", i, len(r.seqs), trades)
		}
		trades = len(r.seqs)
		got, _ := json.Marshal(map[string]any{"bids": r.book["bids"], "asks": r.book["asks"]})
		if string(got) != string(want) {
			t.Fatalf("client %d final book %s, exchange %s", i, got, want)
		}
	}
	if trades == 0 {
		t.Fatal("no trades: the test exercised nothing")
	}
	if err := a.ledger.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// toLevels renders depth as the wire does, decoded generically.
func toLevels(levels []domain.DepthLevel) []any {
	out := []any{}
	for _, l := range levels {
		out = append(out, map[string]any{"price": float64(l.Price), "qty": float64(l.Qty), "orders": float64(l.Orders)})
	}
	return out
}

func TestHealthz(t *testing.T) {
	srv, _ := newServer(t, config{})
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz %v %v", resp, err)
	}
}

func TestShutdownClosesSessionsGoingAway(t *testing.T) {
	srv, a := newServer(t, config{})
	c := dial(t, srv)
	c.register("asha")
	a.gateway.Shutdown()
	var m map[string]any
	for {
		if err := wsjson.Read(c.ctx, c.conn, &m); err != nil {
			if websocket.CloseStatus(err) != websocket.StatusGoingAway {
				t.Fatalf("closed with %v", err)
			}
			break
		}
	}
	// New sessions are refused once shutting down.
	if _, _, err := websocket.Dial(c.ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws", nil); err == nil {
		t.Fatal("dial after shutdown succeeded")
	}
}

func TestConfigWarnings(t *testing.T) {
	for addr, wantWarn := range map[string]bool{"127.0.0.1:8080": false, "localhost:80": false, "[::1]:8080": false,
		":8080": true, "0.0.0.0:8080": true, "10.1.2.3:80": true} {
		if got := len(config{addr: addr}.warnings()) > 0; got != wantWarn {
			t.Errorf("%s: warn=%v", addr, got)
		}
	}
	if len(config{addr: "127.0.0.1:1", origins: []string{"*"}}.warnings()) == 0 {
		t.Error("no warning for origin *")
	}
	trusting := config{addr: "127.0.0.1:1"}
	trusting.gateway.ClientIPHeader = "Fly-Client-IP"
	if len(trusting.warnings()) == 0 {
		t.Error("no warning for a trusted client IP header")
	}
	t.Setenv("MONSOON_CLIENT_IP_HEADER", " Fly-Client-IP ")
	if c, err := configFromEnv(); err != nil || c.gateway.ClientIPHeader != "Fly-Client-IP" {
		t.Errorf("env not read: %+v %v", c.gateway, err)
	}
}

// TestRestartReleasesOrphanHolds runs against Postgres: an order rests, the
// process "restarts" (a second build on the same database), and the hold
// returns to the player because the new books know no orders.
func TestRestartReleasesOrphanHolds(t *testing.T) {
	url := os.Getenv("MONSOON_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("MONSOON_REQUIRE_POSTGRES") == "1" {
			t.Fatal("MONSOON_REQUIRE_POSTGRES=1 but MONSOON_TEST_DATABASE_URL is not set")
		}
		t.Skip("MONSOON_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("cmd_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") //nolint:errcheck
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	cfg := config{databaseURL: url + sep + "search_path=" + schema}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))

	first, err := build(ctx, cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	grant, _ := domain.Transfer("seed", domain.EntryMint, domain.Mint, domain.PlayerAccount(Port, "asha"), domain.Coin, 1000)
	if _, err := first.ledger.Post(ctx, "test", grant); err != nil {
		t.Fatal(err)
	}
	if _, err := first.exchanges[Port].Place(ctx, domain.Rice, domain.PlaceOrder{Player: "asha", ClientOrderID: "x",
		Side: domain.Buy, Type: domain.Limit, Price: 100, Qty: 7}); err != nil {
		t.Fatal(err)
	}
	held, _ := first.ledger.Balance(ctx, domain.HoldAccount(Port, "asha"), domain.Coin)
	first.close()
	if held != 700 {
		t.Fatalf("held %d before restart", held)
	}

	second, err := build(ctx, cfg, quiet)
	if err != nil {
		t.Fatal(err)
	}
	defer second.close()
	if h, _ := second.ledger.Balance(ctx, domain.HoldAccount(Port, "asha"), domain.Coin); h != 0 {
		t.Fatalf("hold %d survived restart", h)
	}
	if err := second.ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBotsProvideLiquidity(t *testing.T) {
	srv, a := newServer(t, config{})
	watcher := dial(t, srv)
	watcher.register("watcher")
	ctx := context.Background()
	for range 20 {
		for _, b := range a.bots {
			if err := b.Step(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []domain.Asset{domain.Rice, domain.Indigo} {
		bids, asks, err := a.exchanges[Port].Depth(g, 0)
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

func TestBotNamesCannotBeClaimed(t *testing.T) {
	srv, _ := newServer(t, config{})
	c := dial(t, srv)
	c.send(ws.Inbound{Type: "hello", Player: "mm-kaveri-rice"})
	if e := c.next(ws.TypeError); e["code"] != ws.CodeNameTaken {
		t.Fatalf("got %v", e)
	}
}

// TestBotNameHeldByPlayerIsNotAdopted: a player who registered a bot name
// before this version reserved it is neither funded nor driven as a bot,
// and their secret still works. A restart funds the real bots only once.
func TestBotNameHeldByPlayerIsNotAdopted(t *testing.T) {
	ctx := context.Background()
	ledger := service.NewLedger(memory.NewLedgerStore())
	players := &memory.PlayerStore{}
	human := sha256.Sum256(bytes.Repeat([]byte{9}, 32))
	if err := players.Register(ctx, "mm-kaveri-rice", human[:], 10); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	goods, coast := domain.Goods(), domain.Coast()
	noMarket := func(string) ws.Market { return nil }
	for run := 1; run <= 2; run++ {
		list, err := newBots(ctx, noMarket, coast, ledger, players, goods, log)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if len(list) != botCount(coast, goods)-1 {
			t.Fatalf("run %d: %d bots, want %d", run, len(list), botCount(coast, goods)-1)
		}
		// Makers requote on staggered ticks, using every phase of the cycle.
		phases := map[int]int{}
		for _, b := range list {
			if mm, ok := b.(*bots.MarketMaker); ok {
				phases[mm.Phase]++
			}
		}
		if len(phases) != botRequote {
			t.Fatalf("maker phases %v, want all %d used", phases, botRequote)
		}
	}
	if !strings.Contains(logs.String(), "bot=mm-kaveri-rice") {
		t.Fatalf("held name not logged: %s", logs.String())
	}
	if n, _ := ledger.Balance(ctx, domain.PlayerAccount(Port, "mm-kaveri-rice"), domain.Rice); n != 0 {
		t.Fatalf("player holding a bot name was credited %d rice", n)
	}
	if hash, _, _ := players.SecretHash(ctx, "mm-kaveri-rice"); !bytes.Equal(hash, human[:]) {
		t.Fatal("player's secret replaced")
	}
	if n, _ := ledger.Balance(ctx, domain.PlayerAccount(Port, "mm-kaveri-jute"), domain.Jute); n != botGoods {
		t.Fatalf("bot funded %d jute after a restart, want %d once", n, botGoods)
	}
	if err := ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

// countBot counts steps.
type countBot struct{ n atomic.Int64 }

func (b *countBot) Step(context.Context) error { b.n.Add(1); return nil }

// TestStopLoopsWaitsForBots: after stop returns, no bot steps again and
// the world ticker has stopped too.
func TestStopLoopsWaitsForBots(t *testing.T) {
	b := &countBot{}
	_, a := newServer(t, config{})
	a.bots = []bots.Bot{b} // the real loops (reconcile, world ticker) with a counting bot
	stop := startLoops(context.Background(), a, true, slog.New(slog.NewTextHandler(io.Discard, nil)))
	deadline := time.Now().Add(10 * time.Second)
	for b.n.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("bot never stepped")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !stop(5 * time.Second) {
		t.Fatal("loops did not stop")
	}
	n := b.n.Load()
	time.Sleep(botInterval + botInterval/2)
	if b.n.Load() != n {
		t.Fatal("a bot stepped after stop returned")
	}
	if !halted(fmt.Errorf("x: %w", service.ErrHalted)) || halted(errors.New("other")) {
		t.Fatal("halted misclassifies")
	}
}

// TestRunStopsLoopsWhenListenFails: a listen error (port in use) returns
// promptly, through the same stop path as a signal.
func TestRunStopsLoopsWhenListenFails(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	errc := make(chan error, 1)
	go func() {
		errc <- run(context.Background(), config{addr: l.Addr().String()}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("run succeeded on a bound address")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after the listen failed")
	}
}

// TestGoodsAreLocalToPorts: every coast port has its own exchange, and a
// purse granted at the home port cannot be sold elsewhere.
func TestGoodsAreLocalToPorts(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	c := dial(t, srv)
	c.send(ws.Inbound{Type: "hello", Player: "asha"})
	w := c.next(ws.TypeWelcome)
	if ps := w["ports"].([]any); len(ps) != len(domain.Coast().Ports) || ps[0] != Port || len(a.exchanges) != len(ps) {
		t.Fatalf("ports %v", ps)
	}
	sell := ws.Inbound{Type: "place", ReqID: "1", Port: "saltmere", Good: "RICE", COID: "s", Side: "sell", OrderType: "limit", Price: 900, Qty: 1}
	c.send(sell)
	if ev := c.next(ws.TypeAck)["events"].([]any)[0].(map[string]any); ev["reason"] != "insufficient-funds" {
		t.Fatalf("sold rice at saltmere that is in kaveri: %v", ev)
	}
	sell.ReqID, sell.Port = "2", Port
	c.send(sell)
	ack := c.next(ws.TypeAck)
	if ev := ack["events"].([]any)[1].(map[string]any); ev["kind"] != "rested" {
		t.Fatalf("home sell %v", ack)
	}
	if _, asks, _ := a.exchanges["saltmere"].Depth(domain.Rice, 1); len(asks) != 0 {
		t.Fatal("order leaked to saltmere's book")
	}
}

// TestCaravanHaulsRiceToSaltmere: dispatch over the socket, watch the
// caravan leave kaveri, and sell the rice once it lands at saltmere.
func TestCaravanHaulsRiceToSaltmere(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	c := dial(t, srv)
	c.register("asha")
	if m := c.next(ws.TypeWorld); len(m["ports"].([]any)) != 5 {
		t.Fatalf("map %v", m)
	}
	c.send(ws.Inbound{Type: "dispatch", ReqID: "d", From: Port, To: "saltmere", Cargo: map[string]int64{"RICE": 20}})
	d := c.next(ws.TypeDispatched)
	if d["reqId"] != "d" || d["caravan"] == "" {
		t.Fatalf("dispatched %v", d)
	}
	for {
		b := c.next(ws.TypeBalances)
		if b["port"] == Port && b["spendable"].(map[string]any)["RICE"].(float64) == startingGoods-20 {
			break
		}
	}
	ctx := context.Background()
	depart, arrive := int64(d["depart"].(float64)), int64(d["arrive"].(float64))
	f, err := a.world.Tick(ctx, depart+1)
	if err != nil {
		t.Fatal(err)
	}
	a.gateway.PublishFrame(ctx, f)
	if cs := c.next(ws.TypeCaravans)["caravans"].([]any); len(cs) != 1 || cs[0].(map[string]any)["owner"] != "asha" {
		t.Fatalf("caravans %v", cs)
	}
	f, err = a.world.Tick(ctx, arrive)
	if err != nil || len(f.Arrivals) != 1 {
		t.Fatalf("arrivals %v %v", f.Arrivals, err)
	}
	a.gateway.PublishFrame(ctx, f)
	if ar := c.next(ws.TypeArrival); ar["to"] != "saltmere" || ar["cargo"].(map[string]any)["RICE"].(float64) != 20 {
		t.Fatalf("arrival %v", ar)
	}
	if b := c.next(ws.TypeBalances); b["port"] != "saltmere" || b["spendable"].(map[string]any)["RICE"].(float64) != 20 {
		t.Fatalf("saltmere balances %v", b)
	}
	c.send(ws.Inbound{Type: "place", ReqID: "s", Port: "saltmere", Good: "RICE", COID: "s", Side: "sell", OrderType: "limit", Price: 1500, Qty: 20})
	if ev := c.next(ws.TypeAck)["events"].([]any)[1].(map[string]any); ev["kind"] != "rested" {
		t.Fatalf("sell at saltmere %v", ev)
	}
	if err := a.ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

// badTripStore serves one good and one poisoned trip, or fails outright.
type badTripStore struct {
	ports.TripStore
	down bool
	good domain.Trip
}

func (s *badTripStore) Active(context.Context) ([]ports.TripRecord, error) {
	if s.down {
		return nil, errors.New("connection refused")
	}
	poisoned := s.good
	poisoned.Caravan, poisoned.Speed = "c0", 0 // would divide by zero
	return []ports.TripRecord{{Trip: poisoned, Status: ports.TripTravelling}, {Trip: s.good, Status: ports.TripTravelling}}, nil
}

// TestRestoreWorldBootsPastBadRecords: one poisoned trip row is logged and
// skipped, the good caravan is on the map, and only an unreadable store
// stops the boot.
func TestRestoreWorldBootsPastBadRecords(t *testing.T) {
	ctx := context.Background()
	coast := domain.Coast()
	route, _ := coast.RouteBetween("kaveri", "saltmere")
	good := domain.Trip{Caravan: "c1", Owner: "asha", Route: route, Speed: 8, Cargo: map[domain.Asset]int64{domain.Rice: 1}}
	store := &badTripStore{TripStore: &memory.TripStore{}, good: good}
	world, err := service.NewWorld(coast, service.NewLedger(memory.NewLedgerStore()), store)
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	if err := restoreWorld(ctx, world, 10, slog.New(slog.NewTextHandler(&logs, nil))); err != nil {
		t.Fatalf("a bad record stopped the boot: %v", err)
	}
	if !strings.Contains(logs.String(), "c0") {
		t.Fatalf("skipped record not logged: %s", logs.String())
	}
	total := 0
	for _, n := range world.Caravans() {
		total += n
	}
	if total != 1 {
		t.Fatalf("%d caravans on the map, want the good one", total)
	}
	store.down = true
	if err := restoreWorld(ctx, world, 10, slog.New(slog.NewTextHandler(io.Discard, nil))); !errors.Is(err, service.ErrTripStoreUnavailable) {
		t.Fatalf("unreadable store: got %v", err)
	}
}

// TestRaidOverWebSocket: ravi's band catches asha's caravan leaving
// kaveri. Hit or miss is the server's roll; either way the books balance,
// and on a hit asha is told and ravi docks the loot at kaveri.
func TestRaidOverWebSocket(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	asha, ravi := dial(t, srv), dial(t, srv)
	asha.register("asha")
	ravi.register("ravi")
	asha.send(ws.Inbound{Type: "dispatch", ReqID: "d", From: Port, To: "saltmere", Cargo: map[string]int64{"RICE": 20}, Escorts: 1})
	caravan := asha.next(ws.TypeDispatched)["caravan"].(string)
	ravi.send(ws.Inbound{Type: "attack", ReqID: "a0", Caravan: caravan})
	if e := ravi.next(ws.TypeError); e["code"] != ws.CodeNoBand {
		t.Fatalf("attack without band %v", e)
	}
	ravi.send(ws.Inbound{Type: "raise", ReqID: "r", Port: Port})
	if b := ravi.next(ws.TypeBand); b["owner"] != "ravi" {
		t.Fatalf("band %v", b)
	}
	ravi.send(ws.Inbound{Type: "attack", ReqID: "a1", Caravan: caravan})
	r := ravi.next(ws.TypeRaid)
	loot := int64(0)
	if r["hit"] == true {
		loot = int64(r["loot"].(map[string]any)["RICE"].(float64))
		if raided := asha.next(ws.TypeRaided); raided["by"] != "ravi" || raided["caravan"] != caravan {
			t.Fatalf("raided %v", raided)
		}
	}
	ravi.send(ws.Inbound{Type: "dock", ReqID: "k"})
	if d := ravi.next(ws.TypeDocked); d["port"] != Port {
		t.Fatalf("docked %v", d)
	}
	ctx := context.Background()
	got, _ := a.ledger.Balance(ctx, domain.PlayerAccount(Port, "ravi"), domain.Rice)
	if got != startingGoods+loot {
		t.Fatalf("ravi has %d rice after looting %d", got, loot)
	}
	if fee, _ := a.ledger.Balance(ctx, domain.EscortSink, domain.Coin); fee != domain.EscortFee {
		t.Fatalf("escort fee %d", fee)
	}
	if err := a.ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestGuildTaxesTradeAndCollectsAtSeasonEnd: tide claims kaveri, sets a 5%
// tax, a trade pays it, and the next season pays it to tide's treasury.
func TestGuildTaxesTradeAndCollectsAtSeasonEnd(t *testing.T) {
	srv, a := newServer(t, withFaucet)
	asha, ravi := dial(t, srv), dial(t, srv)
	asha.register("asha")
	ravi.register("ravi")
	if r := asha.next(ws.TypeRealm); r["season"] == "" {
		t.Fatalf("realm %v", r)
	}
	asha.send(ws.Inbound{Type: "guild-create", ReqID: "g", Guild: "tide"})
	for {
		m := asha.next(ws.TypeGuild)
		if m["reqId"] == "g" {
			if m["guild"] != "tide" {
				t.Fatalf("guild %v", m)
			}
			break
		}
	}
	asha.send(ws.Inbound{Type: "claim", ReqID: "c", Port: Port, Stake: domain.MinClaimStake})
	for {
		r := ravi.next(ws.TypeRealm)
		if cs := r["controls"].([]any); len(cs) == 1 && cs[0].(map[string]any)["guild"] == "tide" {
			break
		}
	}
	asha.send(ws.Inbound{Type: "tax", ReqID: "t", Port: Port, Bps: domain.MaxTaxBps})
	ravi.send(ws.Inbound{Type: "claim", ReqID: "c2", Port: Port, Stake: domain.MinClaimStake})
	if e := ravi.next(ws.TypeError); e["code"] != ws.CodeNoGuild {
		t.Fatalf("claim without guild %v", e)
	}
	asha.send(ws.Inbound{Type: "place", ReqID: "s", Port: Port, Good: "RICE", COID: "s", Side: "sell", OrderType: "limit", Price: 1000, Qty: 2})
	asha.next(ws.TypeAck)
	ravi.send(ws.Inbound{Type: "place", ReqID: "b", Port: Port, Good: "RICE", COID: "b", Side: "buy", OrderType: "limit", Price: 1000, Qty: 2})
	ravi.next(ws.TypeTrade)
	ctx := context.Background()
	if tax, _ := a.ledger.Balance(ctx, domain.TaxSink(Port), domain.Coin); tax != 100 {
		t.Fatalf("tax collected %d", tax)
	}
	_, start := domain.SeasonAt(a.world.Now())
	if _, began, err := a.guilds.SeasonTick(ctx, start+domain.SeasonTicks); !began || err != nil {
		t.Fatalf("season %v %v", began, err)
	}
	if got, _ := a.ledger.Balance(ctx, domain.GuildAccount("tide"), domain.Coin); got != 100 {
		t.Fatalf("treasury %d", got)
	}
	if err := a.ledger.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
}

type frameOnly struct{}

func (frameOnly) Tick(context.Context, int64) (service.Frame, error) { return service.Frame{}, nil }

// retryingSeasons reports a new season on every call, as SeasonTick does
// while a payout keeps failing, and counts the calls.
type retryingSeasons struct{ calls *int }

func (r retryingSeasons) SeasonTick(_ context.Context, tick int64) (domain.Season, bool, error) {
	*r.calls++
	season, _ := domain.SeasonAt(tick)
	return season, true, errors.New("payout failed")
}

type realmCounter struct{ n int }

func (r *realmCounter) PublishRealm() { r.n++ }

// TestSeasonAnnouncedOnce: a payout being retried must not re-announce
// the season to every client on every tick.
func TestSeasonAnnouncedOnce(t *testing.T) {
	realm, calls := &realmCounter{}, 0
	s := &seasonalWorld{world: frameOnly{}, guilds: retryingSeasons{&calls}, gw: realm, announced: -1}
	for tick := int64(10); tick < 50; tick++ { // 2 s of failing ticks
		_, _ = s.Tick(context.Background(), tick)
	}
	if realm.n != 1 {
		t.Fatalf("season announced %d times in one season", realm.n)
	}
	// A failing payout is retried about once a second, not every tick.
	if calls > 3 {
		t.Fatalf("%d season ticks in 40 failing ticks", calls)
	}
	_, _ = s.Tick(context.Background(), domain.SeasonTicks+5)
	if realm.n != 2 {
		t.Fatalf("next season not announced: %d", realm.n)
	}
}

// TestOpenWhenFreeWaitsForALeftoverLease: a port still leased by a killed
// process is retried until free, gives up after the wait, and any other
// error is returned at once.
func TestOpenWhenFreeWaitsForALeftoverLease(t *testing.T) {
	ctx := context.Background()
	var slept time.Duration
	sleep := func(d time.Duration) { slept += d }
	busy := 2
	x, err := openWhenFree(ctx, time.Minute, sleep, func() (*service.Exchange, error) {
		if busy > 0 {
			busy--
			return nil, ports.ErrPortBusy
		}
		return &service.Exchange{}, nil
	})
	if err != nil || x == nil || slept != 4*time.Second {
		t.Fatalf("got %v %v after %s", x, err, slept)
	}
	slept = 0
	if _, err := openWhenFree(ctx, 10*time.Second, sleep, func() (*service.Exchange, error) { return nil, ports.ErrPortBusy }); !errors.Is(err, ports.ErrPortBusy) || slept != 10*time.Second {
		t.Fatalf("busy forever: %v after %s", err, slept)
	}
	slept = 0
	boom := errors.New("db down")
	if _, err := openWhenFree(ctx, time.Minute, sleep, func() (*service.Exchange, error) { return nil, boom }); !errors.Is(err, boom) || slept != 0 {
		t.Fatalf("other error: %v after %s", err, slept)
	}
}
