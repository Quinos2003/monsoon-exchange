// Package ws is the WebSocket gateway: it speaks the JSON protocol in
// protocol.go to browser clients and drives the exchange and ledger.
package ws

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
)

// Market is the exchange as the gateway uses it.
type Market interface {
	Port() string
	Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error)
	Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error)
	Depth(good domain.Asset, n int) (bids, asks []domain.DepthLevel, err error)
}

// Accounts reads balances.
type Accounts interface {
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
}

// Onboarder gives new players their starting purse (idempotent).
type Onboarder interface {
	Grant(ctx context.Context, player string) error
}

// Config tunes the gateway.
type Config struct {
	// OriginPatterns lists allowed browser origins (host patterns, as in
	// websocket.AcceptOptions). Empty allows same-origin only.
	OriginPatterns []string
	// Depth is the number of book levels sent per side.
	Depth int
}

const (
	readLimit    = 4 << 10
	sendBuffer   = 64
	writeTimeout = 5 * time.Second
)

// Gateway serves WebSocket clients.
type Gateway struct {
	market   Market
	accounts Accounts
	faucet   Onboarder
	goods    []domain.Asset
	cfg      Config
	log      *slog.Logger

	mu      sync.Mutex
	clients map[*client]bool
}

type client struct {
	player string
	send   chan any
}

// New returns a gateway for market's goods.
func New(market Market, accounts Accounts, faucet Onboarder, goods []domain.Asset, cfg Config, log *slog.Logger) *Gateway {
	if cfg.Depth <= 0 {
		cfg.Depth = 10
	}
	return &Gateway{market: market, accounts: accounts, faucet: faucet, goods: goods, cfg: cfg, log: log,
		clients: map[*client]bool{}}
}

// ServeHTTP upgrades the request and runs the session until it ends.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: g.cfg.OriginPatterns})
	if err != nil {
		return
	}
	conn.SetReadLimit(readLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	c := &client{send: make(chan any, sendBuffer)}
	go g.writeLoop(ctx, cancel, conn, c.send)
	defer g.drop(c)
	for {
		var in Inbound
		if err := wsjson.Read(ctx, conn, &in); err != nil {
			var syntax *json.SyntaxError
			if errors.As(err, &syntax) {
				g.enqueue(c, Error{Type: TypeError, Code: CodeBadRequest, Message: "malformed JSON"})
				continue
			}
			conn.Close(websocket.StatusNormalClosure, "")
			return
		}
		g.handle(ctx, c, in)
	}
}

// writeLoop owns the connection's writes. It gets the channel itself, not
// the client, because enqueueLocked nils c.send when it gives up on a slow
// client.
func (g *Gateway) writeLoop(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, send <-chan any) {
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			return
		case msg, ok := <-send:
			if !ok {
				conn.Close(websocket.StatusPolicyViolation, "too slow")
				return
			}
			wctx, done := context.WithTimeout(ctx, writeTimeout)
			err := wsjson.Write(wctx, conn, msg)
			done()
			if err != nil {
				return
			}
		}
	}
}

// enqueue sends without blocking; a client that falls a full buffer behind
// is disconnected rather than allowed to stall the exchange.
func (g *Gateway) enqueue(c *client, msg any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.enqueueLocked(c, msg)
}

func (g *Gateway) enqueueLocked(c *client, msg any) {
	if c.send == nil {
		return
	}
	select {
	case c.send <- msg:
	default:
		close(c.send)
		c.send = nil
		delete(g.clients, c)
	}
}

func (g *Gateway) drop(c *client) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.clients, c)
}

func (g *Gateway) fail(c *client, reqID, code, msg string) {
	g.enqueue(c, Error{Type: TypeError, ReqID: reqID, Code: code, Message: msg})
}

func (g *Gateway) handle(ctx context.Context, c *client, in Inbound) {
	if in.Type == "hello" {
		g.hello(ctx, c, in)
		return
	}
	if c.player == "" {
		g.fail(c, in.ReqID, CodeNeedHello, "send hello first")
		return
	}
	good := domain.Asset(in.Good)
	var evs []domain.Event
	var err error
	switch in.Type {
	case "place":
		evs, err = g.market.Place(ctx, good, domain.PlaceOrder{
			Player: c.player, ClientOrderID: in.COID, Side: parseSide(in.Side), Type: parseType(in.OrderType),
			Price: in.Price, Qty: in.Qty, Budget: in.Budget,
		})
	case "cancel":
		evs, err = g.market.Cancel(ctx, good, domain.CancelOrder{Player: c.player, OrderID: in.OrderID})
	default:
		g.fail(c, in.ReqID, CodeBadRequest, "unknown message type")
		return
	}
	if err != nil {
		code := errorCode(err)
		if code == CodeInternal {
			g.log.Error("command failed", "player", c.player, "type", in.Type, "err", err)
			g.fail(c, in.ReqID, code, "internal error")
			return
		}
		g.fail(c, in.ReqID, code, err.Error())
		return
	}
	ack := Ack{Type: TypeAck, ReqID: in.ReqID, Events: make([]Event, len(evs))}
	for i, e := range evs {
		ack.Events[i] = toEvent(e)
	}
	g.enqueue(c, ack)
	g.publish(ctx, good, c.player, evs)
}

func (g *Gateway) hello(ctx context.Context, c *client, in Inbound) {
	if c.player != "" {
		g.fail(c, in.ReqID, CodeBadRequest, "already greeted")
		return
	}
	if err := g.faucet.Grant(ctx, in.Player); err != nil {
		g.fail(c, in.ReqID, errorCode(err), "cannot open account")
		return
	}
	c.player = in.Player
	g.mu.Lock()
	g.clients[c] = true
	g.mu.Unlock()
	goods := make([]string, len(g.goods))
	for i, a := range g.goods {
		goods[i] = string(a)
	}
	g.enqueue(c, Welcome{Type: TypeWelcome, Player: c.player, Port: g.market.Port(), Goods: goods})
	g.sendBalances(ctx, c.player)
	for _, a := range g.goods {
		if b, ok := g.book(a); ok {
			g.enqueue(c, b)
		}
	}
}

// publish fans out the public effects of a command: trade prints and the new
// book to everyone, fresh balances to every player involved. Replayed and
// unsequenced events changed nothing and are not published.
func (g *Gateway) publish(ctx context.Context, good domain.Asset, player string, evs []domain.Event) {
	var trades []any
	involved := []string{player}
	changed := false
	for _, e := range evs {
		if e.Replayed || e.Seq == 0 {
			continue
		}
		changed = true
		if e.Kind == domain.EvTrade {
			trades = append(trades, Trade{Type: TypeTrade, Good: string(good), Seq: e.Seq, Price: e.Price, Qty: e.Qty, Side: sideName(e.Side)})
			involved = append(involved, e.Maker)
		}
		if e.Kind == domain.EvCancelled {
			involved = append(involved, e.Player)
		}
	}
	if !changed {
		return
	}
	book, ok := g.book(good)
	g.mu.Lock()
	for c := range g.clients {
		for _, t := range trades {
			g.enqueueLocked(c, t)
		}
		if ok {
			g.enqueueLocked(c, book)
		}
	}
	g.mu.Unlock()
	seen := map[string]bool{}
	for _, p := range involved {
		if !seen[p] {
			seen[p] = true
			g.sendBalances(ctx, p)
		}
	}
}

func (g *Gateway) book(good domain.Asset) (Book, bool) {
	bids, asks, err := g.market.Depth(good, g.cfg.Depth)
	if err != nil {
		return Book{}, false
	}
	return Book{Type: TypeBook, Good: string(good), Bids: toLevels(bids), Asks: toLevels(asks)}, true
}

func (g *Gateway) sendBalances(ctx context.Context, player string) {
	port := g.market.Port()
	spend, err1 := g.accounts.AccountBalances(ctx, domain.PlayerAccount(port, player))
	held, err2 := g.accounts.AccountBalances(ctx, domain.HoldAccount(port, player))
	if err := errors.Join(err1, err2); err != nil {
		g.log.Error("read balances", "player", player, "err", err)
		return
	}
	msg := Balances{Type: TypeBalances, Spendable: map[string]int64{}, Held: map[string]int64{}}
	for a, v := range spend {
		msg.Spendable[string(a)] = v
	}
	for a, v := range held {
		msg.Held[string(a)] = v
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for c := range g.clients {
		if c.player == player {
			g.enqueueLocked(c, msg)
		}
	}
}

// publishingMarket forwards to the gateway's market and publishes the
// results, so commands from other inbound adapters (bots) reach clients.
type publishingMarket struct{ g *Gateway }

// Market returns a Market whose commands are published to connected
// clients like those placed over WebSocket.
func (g *Gateway) Market() Market { return publishingMarket{g} }

func (m publishingMarket) Port() string { return m.g.market.Port() }

func (m publishingMarket) Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error) {
	evs, err := m.g.market.Place(ctx, good, cmd)
	if err == nil {
		m.g.publish(ctx, good, cmd.Player, evs)
	}
	return evs, err
}

func (m publishingMarket) Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error) {
	evs, err := m.g.market.Cancel(ctx, good, cmd)
	if err == nil {
		m.g.publish(ctx, good, cmd.Player, evs)
	}
	return evs, err
}

func (m publishingMarket) Depth(good domain.Asset, n int) (bids, asks []domain.DepthLevel, err error) {
	return m.g.market.Depth(good, n)
}
