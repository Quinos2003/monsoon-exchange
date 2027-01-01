package ws

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

type fakeMarket struct {
	port      string
	calls     int
	evs       []domain.Event
	err       error
	remaining int64
}

func (f *fakeMarket) Port() string {
	if f.port == "" {
		return "kaveri"
	}
	return f.port
}
func (f *fakeMarket) Place(context.Context, domain.Asset, domain.PlaceOrder) ([]domain.Event, error) {
	f.calls++
	return f.evs, f.err
}
func (f *fakeMarket) Cancel(context.Context, domain.Asset, domain.CancelOrder) ([]domain.Event, error) {
	return f.evs, f.err
}
func (f *fakeMarket) Depth(domain.Asset, int) (bids, asks []domain.DepthLevel, err error) {
	return []domain.DepthLevel{{Price: 10, Qty: 1, Orders: 1}}, nil, nil
}
func (f *fakeMarket) Remaining(domain.Asset, uint64) int64 { return f.remaining }

type fakeAccounts struct{}

func (fakeAccounts) AccountBalances(context.Context, domain.AccountID) (map[domain.Asset]int64, error) {
	return map[domain.Asset]int64{domain.Coin: 5}, nil
}

// fakeAuth registers names with their secrets in a map.
type fakeAuth map[string][]byte

func (f fakeAuth) Register(_ context.Context, name string, secret []byte) error {
	if !domain.ValidName(name) {
		return domain.ErrInvalidAccount
	}
	if _, ok := f[name]; ok {
		return ports.ErrPlayerExists
	}
	f[name] = secret
	return nil
}

func (f fakeAuth) Verify(_ context.Context, name string, secret []byte) error {
	if s, ok := f[name]; !ok || !bytes.Equal(s, secret) {
		return service.ErrBadCredentials
	}
	return nil
}

type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }

func newTestGateway(m *fakeMarket) (*Gateway, *testClock) {
	g := New([]Market{m}, fakeAccounts{}, fakeAuth{}, []domain.Asset{domain.Rice}, Config{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	clock := &testClock{t: time.Unix(1_000_000, 0)}
	g.now = clock.now
	return g, clock
}

func newClient(g *Gateway, ip string) *client {
	return &client{ip: ip, send: make(chan any, sendBuffer), commands: newBucket(g.cfg.CommandRate, g.cfg.CommandBurst, g.now())}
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

// register greets a new name and returns the client and its secret.
func register(t *testing.T, g *Gateway, name string) (*client, string) {
	t.Helper()
	c := newClient(g, "10.0.0."+name)
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: name})
	msgs := drain(c)
	if _, ok := msgs[0].(Welcome); !ok || len(msgs) < 3 {
		t.Fatalf("hello produced %s: %+v", types(msgs), msgs)
	}
	secret := msgs[0].(Welcome).Secret
	if raw, err := base64.RawURLEncoding.DecodeString(secret); err != nil || len(raw) != secretBytes {
		t.Fatalf("bad secret %q", secret)
	}
	return c, secret
}

func lastError(t *testing.T, c *client) Error {
	t.Helper()
	msgs := drain(c)
	if len(msgs) == 0 {
		t.Fatal("no message")
	}
	e, ok := msgs[len(msgs)-1].(Error)
	if !ok {
		t.Fatalf("want error, got %s", types(msgs))
	}
	return e
}

// TestHijackRejected is the regression for claiming another player's name.
func TestHijackRejected(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{evs: []domain.Event{{Seq: 1, Kind: domain.EvCancelled}}})
	_, secret := register(t, g, "victim")
	thief := newClient(g, "10.9.9.9")
	g.handle(context.Background(), thief, Inbound{Type: "hello", Player: "victim"})
	if e := lastError(t, thief); e.Code != CodeNameTaken {
		t.Fatalf("got %+v", e)
	}
	g.handle(context.Background(), thief, Inbound{Type: "hello", Player: "victim", Secret: "AAAA"})
	if e := lastError(t, thief); e.Code != CodeBadCredentials {
		t.Fatalf("got %+v", e)
	}
	g.handle(context.Background(), thief, Inbound{Type: "cancel", ReqID: "1", OrderID: 1})
	if e := lastError(t, thief); e.Code != CodeNeedHello {
		t.Fatalf("unauthenticated cancel: %+v", e)
	}
	// The owner logs in again with the secret.
	owner := newClient(g, "10.0.0.1")
	g.handle(context.Background(), owner, Inbound{Type: "hello", Player: "victim", Secret: secret})
	if got := types(drain(owner)); got != "[ws.Welcome ws.Balances ws.Book]" {
		t.Fatalf("login got %s", got)
	}
}

func TestHelloRequiredAndValidated(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{})
	c := newClient(g, "10.0.0.1")
	g.handle(context.Background(), c, Inbound{Type: "place", ReqID: "1"})
	if e := lastError(t, c); e.Code != CodeNeedHello {
		t.Fatalf("got %+v", e)
	}
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "Bad Name"})
	if e := lastError(t, c); e.Code != CodeInvalidPlayer {
		t.Fatalf("got %+v", e)
	}
}

func TestHelloRateLimitedPerIP(t *testing.T) {
	g, clock := newTestGateway(&fakeMarket{})
	c := newClient(g, "10.1.1.1")
	for i := 0; i < int(g.cfg.HelloBurst); i++ {
		g.handle(context.Background(), c, Inbound{Type: "hello", Player: "x", Secret: "AAAA"})
		if e := lastError(t, c); e.Code != CodeBadCredentials {
			t.Fatalf("attempt %d: %+v", i, e)
		}
	}
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "x", Secret: "AAAA"})
	if e := lastError(t, c); e.Code != CodeRateLimited {
		t.Fatalf("got %+v", e)
	}
	other := newClient(g, "10.2.2.2")
	g.handle(context.Background(), other, Inbound{Type: "hello", Player: "x", Secret: "AAAA"})
	if e := lastError(t, other); e.Code != CodeBadCredentials {
		t.Fatalf("other IP limited: %+v", e)
	}
	clock.t = clock.t.Add(time.Minute)
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "x", Secret: "AAAA"})
	if e := lastError(t, c); e.Code != CodeBadCredentials {
		t.Fatalf("not refilled: %+v", e)
	}
}

func TestCommandsRateLimited(t *testing.T) {
	g, clock := newTestGateway(&fakeMarket{evs: []domain.Event{{Seq: 1, Kind: domain.EvRejected, Player: "asha"}}})
	c, _ := register(t, g, "asha")
	limited := 0
	for i := 0; i < int(g.cfg.CommandBurst)+5; i++ {
		g.handle(context.Background(), c, Inbound{Type: "cancel", ReqID: "1"})
		for _, m := range drain(c) {
			if e, ok := m.(Error); ok && e.Code == CodeRateLimited {
				limited++
			}
		}
	}
	if limited != 5 {
		t.Fatalf("%d limited, want 5", limited)
	}
	clock.t = clock.t.Add(time.Second)
	g.handle(context.Background(), c, Inbound{Type: "cancel", ReqID: "1"})
	if got := types(drain(c)); !strings.HasPrefix(got, "[ws.Ack") {
		t.Fatalf("not refilled: %s", got)
	}
}

func TestReplayIsAckedButNotPublished(t *testing.T) {
	m := &fakeMarket{evs: []domain.Event{{Seq: 3, Kind: domain.EvAccepted, Replayed: true}}}
	g, _ := newTestGateway(m)
	asha, _ := register(t, g, "asha")
	ravi, _ := register(t, g, "ravi")
	g.handle(context.Background(), asha, Inbound{Type: "place", ReqID: "7"})
	if got := types(drain(asha)); got != "[ws.Ack]" {
		t.Fatalf("asha got %s", got)
	}
	if got := drain(ravi); len(got) != 0 {
		t.Fatalf("replay published to ravi: %s", types(got))
	}
}

func TestTradeFanOutAndPrivateFills(t *testing.T) {
	m := &fakeMarket{remaining: 4, evs: []domain.Event{
		{Seq: 1, Kind: domain.EvAccepted, Player: "asha", OrderID: 9, Qty: 3},
		{Seq: 2, Kind: domain.EvTrade, Player: "asha", OrderID: 9, Maker: "ravi", MakerOrderID: 5, Side: domain.Buy, Price: 10, Qty: 1},
	}}
	g, _ := newTestGateway(m)
	asha, _ := register(t, g, "asha")
	ravi, _ := register(t, g, "ravi")
	meera, _ := register(t, g, "meera")
	g.handle(context.Background(), asha, Inbound{Type: "place", ReqID: "1"})
	am := drain(asha)
	if got := types(am); got != "[ws.Ack ws.Trade ws.Fill ws.Book ws.Balances]" {
		t.Fatalf("asha got %s", got)
	}
	if f := am[2].(Fill); f.OrderID != 9 || f.Side != "buy" || f.Remaining != 2 || f.Qty != 1 {
		t.Fatalf("taker fill %+v", f)
	}
	rm := drain(ravi)
	if got := types(rm); got != "[ws.Trade ws.Fill ws.Book ws.Balances]" {
		t.Fatalf("ravi got %s", got)
	}
	if f := rm[1].(Fill); f.OrderID != 5 || f.Side != "sell" || f.Remaining != 4 {
		t.Fatalf("maker fill %+v", f)
	}
	if got := types(drain(meera)); got != "[ws.Trade ws.Book]" {
		t.Fatalf("meera got %s", got)
	}
}

func TestErrorsUseFixedMessages(t *testing.T) {
	cases := map[error]string{
		domain.ErrInsufficientFunds:   CodeFunds,
		domain.ErrIdempotencyConflict: CodeConflict,
		service.ErrUnknownGood:        CodeUnknownGood,
		service.ErrHalted:             CodeHalted,
		errors.New("boom"):            CodeInternal,
	}
	for err, want := range cases {
		m := &fakeMarket{err: fmt.Errorf("player:kaveri:asha COIN detail: %w", err)}
		g, _ := newTestGateway(m)
		c, _ := register(t, g, "asha")
		g.handle(context.Background(), c, Inbound{Type: "cancel", ReqID: "9"})
		e := lastError(t, c)
		if e.Code != want || e.ReqID != "9" || e.Message != codeMessages[want] || strings.Contains(e.Message, "player:") {
			t.Errorf("%v: got %+v", err, e)
		}
	}
}

func TestEveryCodeHasAMessage(t *testing.T) {
	for _, code := range []string{CodeBadRequest, CodeNeedHello, CodeFunds, CodeConflict, CodeUnknownGood, CodeHalted,
		CodeInvalidPlayer, CodeNameTaken, CodeBadCredentials, CodeRegistrationClosed, CodeRateLimited, CodeInternal} {
		if codeMessages[code] == "" {
			t.Errorf("%s has no message", code)
		}
	}
}

func TestSlowClientIsDropped(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{})
	c, _ := register(t, g, "asha")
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

// TestMalformedSecretIsBadCredentials checks a non-base64 or wrong-length
// secret gets the same answer as a wrong one, logged at WARN without the value.
func TestMalformedSecretIsBadCredentials(t *testing.T) {
	long := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, secretBytes+1))
	for name, secret := range map[string]string{
		"not base64":   "!!not*base64!!",
		"too short":    "AAAA",
		"too long":     long,
		"padded input": base64.URLEncoding.EncodeToString(bytes.Repeat([]byte{1}, secretBytes)),
	} {
		t.Run(name, func(t *testing.T) {
			g, _ := newTestGateway(&fakeMarket{})
			var logs bytes.Buffer
			g.log = slog.New(slog.NewTextHandler(&logs, nil))
			register(t, g, "asha")
			c := newClient(g, "10.0.0.1")
			g.handle(context.Background(), c, Inbound{Type: "hello", Player: "asha", Secret: secret})
			if e := lastError(t, c); e.Code != CodeBadCredentials {
				t.Fatalf("got %+v", e)
			}
			out := logs.String()
			if !strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") {
				t.Fatalf("want WARN only, got %q", out)
			}
			if strings.Contains(out, secret) {
				t.Fatalf("secret leaked into logs: %q", out)
			}
		})
	}
}

func TestCommandsRouteByPort(t *testing.T) {
	ev := []domain.Event{{Seq: 1, Kind: domain.EvAccepted, Player: "asha", OrderID: 1}, {Seq: 2, Kind: domain.EvRested, Player: "asha", OrderID: 1}}
	home, away := &fakeMarket{evs: ev}, &fakeMarket{port: "saltmere", evs: ev}
	g := New([]Market{home, away}, fakeAccounts{}, fakeAuth{}, []domain.Asset{domain.Rice}, Config{},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	c := newClient(g, "10.0.0.1")
	g.handle(context.Background(), c, Inbound{Type: "hello", Player: "asha"})
	msgs := drain(c)
	if got := types(msgs); got != "[ws.Welcome ws.Balances ws.Balances ws.Book ws.Book]" {
		t.Fatalf("hello got %s", got)
	}
	if w := msgs[0].(Welcome); w.Port != "kaveri" || len(w.Ports) != 2 || w.Ports[1] != "saltmere" {
		t.Fatalf("welcome %+v", w)
	}
	if b := msgs[4].(Book); b.Port != "saltmere" {
		t.Fatalf("book %+v", b)
	}
	g.handle(context.Background(), c, Inbound{Type: "place", ReqID: "1", Port: "saltmere", Good: "RICE"})
	out := drain(c)
	if away.calls != 1 || home.calls != 0 {
		t.Fatalf("calls home %d away %d", home.calls, away.calls)
	}
	if got := types(out); got != "[ws.Ack ws.Book ws.Balances]" || out[1].(Book).Port != "saltmere" || out[2].(Balances).Port != "saltmere" {
		t.Fatalf("got %s %+v", got, out)
	}
	g.handle(context.Background(), c, Inbound{Type: "place", ReqID: "2", Good: "RICE"})
	if drain(c); home.calls != 1 {
		t.Fatal("portless command did not go home")
	}
	g.handle(context.Background(), c, Inbound{Type: "place", ReqID: "3", Port: "atlantis", Good: "RICE"})
	if e := lastError(t, c); e.Code != CodeUnknownPort {
		t.Fatalf("got %+v", e)
	}
	if m := g.Market("saltmere"); m.Port() != "saltmere" {
		t.Fatal("publishing market port")
	}
}

// TestClientIPHeader: hellos are limited by the trusted proxy header only
// when it is configured and holds an IP; otherwise by the TCP peer.
func TestClientIPHeader(t *testing.T) {
	req := func(header string) *http.Request {
		r := httptest.NewRequest("GET", "/ws", nil)
		r.RemoteAddr = "10.0.0.9:5555" // the proxy
		if header != "" {
			r.Header.Set("Fly-Client-IP", header)
		}
		return r
	}
	g, _ := newTestGateway(&fakeMarket{})
	if ip := g.clientIP(req("203.0.113.7")); ip != "10.0.0.9" {
		t.Fatalf("header trusted without being configured: %s", ip)
	}
	g.cfg.ClientIPHeader = "Fly-Client-IP"
	for header, want := range map[string]string{"203.0.113.7": "203.0.113.7", " 2001:db8::1 ": "2001:db8::", "": "10.0.0.9", "not-an-ip": "10.0.0.9"} {
		if ip := g.clientIP(req(header)); ip != want {
			t.Errorf("header %q: got %s, want %s", header, ip, want)
		}
	}
}

// TestIPv6SharesItsSlash64: one host can rotate through a whole /64, so
// all of it is one hello bucket, on the header and peer-address paths.
func TestIPv6SharesItsSlash64(t *testing.T) {
	g, _ := newTestGateway(&fakeMarket{})
	peer := func(addr string) string {
		r := httptest.NewRequest("GET", "/ws", nil)
		r.RemoteAddr = addr
		return g.clientIP(r)
	}
	if a, b := peer("[2001:db8:1:2::1]:1"), peer("[2001:db8:1:2:ffff:ffff:ffff:ffff]:2"); a != b {
		t.Fatalf("one /64 got two buckets: %s %s", a, b)
	}
	if a, b := peer("[2001:db8:1:2::1]:1"), peer("[2001:db8:1:3::1]:1"); a == b {
		t.Fatal("different /64s shared a bucket")
	}
	if a, b := peer("198.51.100.1:1"), peer("198.51.100.2:1"); a == b {
		t.Fatal("IPv4 addresses must stay distinct")
	}
	g.cfg.ClientIPHeader = "Fly-Client-IP"
	r := httptest.NewRequest("GET", "/ws", nil)
	r.Header.Set("Fly-Client-IP", "2001:db8:1:2::abcd")
	if got := g.clientIP(r); got != peer("[2001:db8:1:2::1]:1") {
		t.Fatalf("header path not masked: %s", got)
	}
}
