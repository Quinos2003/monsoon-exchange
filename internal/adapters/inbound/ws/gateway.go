// Package ws is the WebSocket gateway: it speaks the JSON protocol in
// protocol.go to browser clients and drives the exchange and ledger.
package ws

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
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
	Remaining(good domain.Asset, orderID uint64) int64
}

// Accounts reads balances.
type Accounts interface {
	AccountBalances(ctx context.Context, account domain.AccountID) (map[domain.Asset]int64, error)
}

// Auth registers and verifies players.
type Auth interface {
	Register(ctx context.Context, name string, secret []byte) error
	Verify(ctx context.Context, name string, secret []byte) error
}

// Config tunes the gateway. Zero fields take the defaults below.
type Config struct {
	// OriginPatterns lists allowed browser origins (host patterns, as in
	// websocket.AcceptOptions). Empty allows same-origin only. Never use
	// "*": any site could then drive a logged-in player's session.
	OriginPatterns []string
	// Depth is the number of book levels sent per side.
	Depth int
	// MaxConns caps concurrent connections; more get HTTP 503.
	MaxConns int
	// CommandRate and CommandBurst bound place/cancel per connection.
	CommandRate  float64 // per second
	CommandBurst float64
	// HelloRate and HelloBurst bound hello attempts per client IP.
	HelloRate  float64 // per second
	HelloBurst float64
	// ClientIPHeader, if set, names a request header holding the client's
	// IP, set by a reverse proxy in front (Fly sets Fly-Client-IP). Without
	// it every client behind a proxy shares the proxy's IP and one hello
	// bucket. Only set it behind a proxy that overwrites the header, or
	// clients can pick their own bucket. Empty uses the TCP peer address.
	ClientIPHeader string
}

func (c *Config) defaults() {
	if c.Depth <= 0 {
		c.Depth = 10
	}
	if c.MaxConns <= 0 {
		c.MaxConns = 500
	}
	if c.CommandRate <= 0 {
		c.CommandRate, c.CommandBurst = 20, 40
	}
	if c.HelloRate <= 0 {
		c.HelloRate, c.HelloBurst = 1.0/6, 5 // 10 a minute
	}
}

const (
	readLimit    = 4 << 10
	sendBuffer   = 64
	writeTimeout = 5 * time.Second
	secretBytes  = 32
)

// Gateway serves WebSocket clients.
//
// Ordering: pubMu is held from the market call through building every
// message it causes (including book and balance snapshots) until they are
// queued to all clients. Every client therefore sees trades in sequence
// order and never a book or balance older than one it already has. All
// writes to the market must go through the gateway or Market().
type Gateway struct {
	markets  map[string]Market
	ports    []string // first is the home port
	accounts Accounts
	auth     Auth
	goods    []domain.Asset
	world    WorldService // nil until AttachWorld
	guilds   GuildService // nil until AttachGuilds
	tick     func() int64
	cfg      Config
	log      *slog.Logger
	now      func() time.Time

	pubMu sync.Mutex

	mu       sync.Mutex // guards clients, conns, hellos and closing
	clients  map[*client]bool
	closing  bool
	sessions sync.WaitGroup
	conns    map[*websocket.Conn]bool
	hellos   map[string]*bucket // per client IP
}

type client struct {
	player   string
	interest []domain.ZoneID // zones whose caravans it is sent; guarded by Gateway.mu
	ip       string
	send     chan any
	commands *bucket
}

// New returns a gateway for markets, one per port, each trading goods.
// The first market's port is the home port: new players start there and
// commands without a port go there.
func New(markets []Market, accounts Accounts, auth Auth, goods []domain.Asset, cfg Config, log *slog.Logger) *Gateway {
	cfg.defaults()
	g := &Gateway{markets: map[string]Market{}, accounts: accounts, auth: auth, goods: goods, cfg: cfg, log: log,
		now: time.Now, clients: map[*client]bool{}, conns: map[*websocket.Conn]bool{}, hellos: map[string]*bucket{}}
	for _, m := range markets {
		if _, dup := g.markets[m.Port()]; dup {
			panic("ws: two markets for port " + m.Port())
		}
		g.markets[m.Port()] = m
		g.ports = append(g.ports, m.Port())
	}
	if len(g.ports) == 0 {
		panic("ws: no markets")
	}
	return g
}

// market resolves a command's port; "" means the home port.
func (g *Gateway) market(port string) (string, Market, bool) {
	if port == "" {
		port = g.ports[0]
	}
	m, ok := g.markets[port]
	return port, m, ok
}

// ServeHTTP upgrades the request and runs the session until it ends.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	refuse := g.closing || len(g.conns) >= g.cfg.MaxConns
	if !refuse {
		g.sessions.Add(1)
	}
	g.mu.Unlock()
	if refuse {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	defer g.sessions.Done()
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: g.cfg.OriginPatterns})
	if err != nil {
		return
	}
	conn.SetReadLimit(readLimit)
	g.mu.Lock()
	closing := g.closing
	if !closing {
		g.conns[conn] = true
	}
	g.mu.Unlock()
	if closing {
		conn.Close(websocket.StatusGoingAway, "server shutting down")
		return
	}
	defer func() {
		g.mu.Lock()
		delete(g.conns, conn)
		g.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	ip := g.clientIP(r)
	c := &client{ip: ip, send: make(chan any, sendBuffer),
		commands: newBucket(g.cfg.CommandRate, g.cfg.CommandBurst, g.now())}
	go g.writeLoop(ctx, cancel, conn, c.send)
	defer g.drop(c)
	for {
		var in Inbound
		if err := wsjson.Read(ctx, conn, &in); err != nil {
			var syntax *json.SyntaxError
			if errors.As(err, &syntax) {
				g.fail(c, "", CodeBadRequest, err)
				continue
			}
			conn.Close(websocket.StatusNormalClosure, "")
			return
		}
		g.handle(ctx, c, in)
	}
}

// Shutdown refuses new sessions, closes every connection with
// StatusGoingAway and waits for all sessions to end. Call it before closing
// the exchange so no session acts on a closed market.
func (g *Gateway) Shutdown() {
	g.mu.Lock()
	g.closing = true
	conns := make([]*websocket.Conn, 0, len(g.conns))
	for c := range g.conns {
		conns = append(conns, c)
	}
	g.mu.Unlock()
	var wg sync.WaitGroup
	for _, c := range conns {
		wg.Go(func() { c.Close(websocket.StatusGoingAway, "server shutting down") })
	}
	wg.Wait()
	g.sessions.Wait()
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

// fail sends the fixed message for code and logs the detail server-side.
func (g *Gateway) fail(c *client, reqID, code string, detail error) {
	if detail != nil {
		level := slog.LevelInfo
		if code == CodeInternal {
			level = slog.LevelError
		}
		g.log.Log(context.Background(), level, "request failed", "player", c.player, "code", code, "err", detail)
	}
	g.enqueue(c, Error{Type: TypeError, ReqID: reqID, Code: code, Message: codeMessages[code]})
}

func (g *Gateway) handle(ctx context.Context, c *client, in Inbound) {
	if in.Type == "hello" {
		g.hello(ctx, c, in)
		return
	}
	if c.player == "" {
		g.fail(c, in.ReqID, CodeNeedHello, nil)
		return
	}
	if !c.commands.take(g.now()) {
		g.fail(c, in.ReqID, CodeRateLimited, nil)
		return
	}
	switch in.Type {
	case "dispatch":
		g.dispatch(ctx, c, in)
		return
	case "watch":
		g.watch(c, in)
		return
	case "raise", "steer", "attack", "dock":
		g.raid(ctx, c, in)
		return
	case "guild-create", "guild-join", "guild-leave", "claim", "tax":
		g.guild(ctx, c, in)
		return
	}
	port, market, ok := g.market(in.Port)
	if !ok {
		g.fail(c, in.ReqID, CodeUnknownPort, nil)
		return
	}
	good := domain.Asset(in.Good)
	g.pubMu.Lock()
	defer g.pubMu.Unlock()
	var evs []domain.Event
	var err error
	switch in.Type {
	case "place":
		evs, err = market.Place(ctx, good, domain.PlaceOrder{
			Player: c.player, ClientOrderID: in.COID, Side: parseSide(in.Side), Type: parseType(in.OrderType),
			Price: in.Price, Qty: in.Qty, Budget: in.Budget,
		})
	case "cancel":
		evs, err = market.Cancel(ctx, good, domain.CancelOrder{Player: c.player, OrderID: in.OrderID})
	default:
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	if err != nil {
		// Events returned with an error must not be published.
		g.fail(c, in.ReqID, errorCode(err), err)
		return
	}
	ack := Ack{Type: TypeAck, ReqID: in.ReqID, Events: make([]Event, len(evs))}
	for i, e := range evs {
		ack.Events[i] = toEvent(e)
	}
	g.enqueue(c, ack)
	g.publishLocked(ctx, port, good, evs)
}

func (g *Gateway) allowHello(ip string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	b := g.hellos[ip]
	if b == nil {
		if len(g.hellos) > 10_000 { // bound memory: forget everyone
			g.hellos = map[string]*bucket{}
		}
		b = newBucket(g.cfg.HelloRate, g.cfg.HelloBurst, g.now())
		g.hellos[ip] = b
	}
	return b.take(g.now())
}

// hello registers a new name (returning its secret once) or logs in with
// a secret. The session is bound to the name only after that succeeds.
func (g *Gateway) hello(ctx context.Context, c *client, in Inbound) {
	if c.player != "" {
		g.fail(c, in.ReqID, CodeBadRequest, nil)
		return
	}
	if !g.allowHello(c.ip) {
		g.fail(c, in.ReqID, CodeRateLimited, nil)
		return
	}
	welcome := Welcome{Type: TypeWelcome, Player: in.Player, Port: g.ports[0], Ports: g.ports}
	if in.Secret == "" {
		secret := make([]byte, secretBytes)
		if _, err := rand.Read(secret); err != nil {
			g.fail(c, in.ReqID, CodeInternal, err)
			return
		}
		if err := g.auth.Register(ctx, in.Player, secret); err != nil {
			g.fail(c, in.ReqID, errorCode(err), err)
			return
		}
		welcome.Secret = base64.RawURLEncoding.EncodeToString(secret)
	} else {
		secret, err := base64.RawURLEncoding.DecodeString(in.Secret)
		if err != nil || len(secret) != secretBytes {
			// A malformed secret gets the same answer as a wrong one. The
			// value is never logged.
			g.log.Warn("malformed secret", "player", in.Player, "ip", c.ip)
			g.fail(c, in.ReqID, CodeBadCredentials, nil)
			return
		}
		if err := g.auth.Verify(ctx, in.Player, secret); err != nil {
			code := errorCode(err)
			if code != CodeInternal {
				code = CodeBadCredentials
			}
			g.fail(c, in.ReqID, code, err)
			return
		}
	}
	for _, a := range g.goods {
		welcome.Goods = append(welcome.Goods, string(a))
	}
	// Snapshots are taken under pubMu so nothing published later is older.
	g.pubMu.Lock()
	defer g.pubMu.Unlock()
	c.player = in.Player
	g.mu.Lock()
	g.clients[c] = true
	g.mu.Unlock()
	g.enqueue(c, welcome)
	g.greetWorld(c)
	g.greetGuild(ctx, c)
	g.sendBalances(ctx, c.player)
	for _, port := range g.ports {
		for _, a := range g.goods {
			if b, ok := g.book(port, a); ok {
				g.enqueue(c, b)
			}
		}
	}
}

// publishLocked fans out the effects of a command; pubMu must be held. Each
// trade becomes a public print plus a private fill for each party; then the
// new book goes to everyone and fresh balances to every player involved.
// Replayed and unsequenced events changed nothing and are not published.
func (g *Gateway) publishLocked(ctx context.Context, port string, good domain.Asset, evs []domain.Event) {
	var public []any
	private := map[string][]any{}
	var involved []string
	takerLeft := map[uint64]int64{}
	changed := false
	for _, e := range evs {
		if e.Replayed || e.Seq == 0 {
			continue
		}
		changed = true
		switch e.Kind {
		case domain.EvAccepted:
			takerLeft[e.OrderID] = e.Qty
			involved = append(involved, e.Player)
		case domain.EvTrade:
			public = append(public, Trade{Type: TypeTrade, Port: port, Good: string(good), Seq: e.Seq, Price: e.Price, Qty: e.Qty, Side: sideName(e.Side)})
			takerLeft[e.OrderID] -= e.Qty
			makerSide := domain.Sell
			if e.Side == domain.Sell {
				makerSide = domain.Buy
			}
			private[e.Player] = append(private[e.Player], Fill{Type: TypeFill, Port: port, Good: string(good), Seq: e.Seq,
				OrderID: e.OrderID, Side: sideName(e.Side), Price: e.Price, Qty: e.Qty, Remaining: takerLeft[e.OrderID]})
			private[e.Maker] = append(private[e.Maker], Fill{Type: TypeFill, Port: port, Good: string(good), Seq: e.Seq,
				OrderID: e.MakerOrderID, Side: sideName(makerSide), Price: e.Price, Qty: e.Qty,
				Remaining: g.markets[port].Remaining(good, e.MakerOrderID)})
			involved = append(involved, e.Player, e.Maker)
		case domain.EvCancelled, domain.EvRested, domain.EvRejected:
			involved = append(involved, e.Player)
		}
	}
	if !changed {
		return
	}
	book, ok := g.book(port, good)
	g.mu.Lock()
	for c := range g.clients {
		for _, m := range public {
			g.enqueueLocked(c, m)
		}
		for _, m := range private[c.player] {
			g.enqueueLocked(c, m)
		}
		if ok {
			g.enqueueLocked(c, book)
		}
	}
	g.mu.Unlock()
	seen := map[string]bool{}
	for _, p := range involved {
		if p != "" && !seen[p] {
			seen[p] = true
			g.sendPortBalances(ctx, port, p)
		}
	}
}

func (g *Gateway) book(port string, good domain.Asset) (Book, bool) {
	bids, asks, err := g.markets[port].Depth(good, g.cfg.Depth)
	if err != nil {
		return Book{}, false
	}
	return Book{Type: TypeBook, Port: port, Good: string(good), Bids: toLevels(bids), Asks: toLevels(asks)}, true
}

// sendBalances sends player's balances at every port.
func (g *Gateway) sendBalances(ctx context.Context, player string) {
	for _, port := range g.ports {
		g.sendPortBalances(ctx, port, player)
	}
}

func (g *Gateway) sendPortBalances(ctx context.Context, port, player string) {
	spend, err1 := g.accounts.AccountBalances(ctx, domain.PlayerAccount(port, player))
	held, err2 := g.accounts.AccountBalances(ctx, domain.HoldAccount(port, player))
	if err := errors.Join(err1, err2); err != nil {
		g.log.Error("read balances", "player", player, "err", err)
		return
	}
	msg := Balances{Type: TypeBalances, Port: port, Spendable: map[string]int64{}, Held: map[string]int64{}}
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

// publishingMarket forwards to one port's market under pubMu and publishes
// the results, so commands from other inbound adapters (bots) reach
// clients in order with player commands.
type publishingMarket struct {
	g    *Gateway
	port string
}

// Market returns port's market with publishing, for other inbound
// adapters. It panics for an unknown port.
func (g *Gateway) Market(port string) Market {
	if _, ok := g.markets[port]; !ok {
		panic("ws: unknown port " + port)
	}
	return publishingMarket{g, port}
}

func (m publishingMarket) Port() string { return m.port }

func (m publishingMarket) Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error) {
	m.g.pubMu.Lock()
	defer m.g.pubMu.Unlock()
	evs, err := m.g.markets[m.port].Place(ctx, good, cmd)
	if err == nil {
		m.g.publishLocked(ctx, m.port, good, evs)
	}
	return evs, err
}

func (m publishingMarket) Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error) {
	m.g.pubMu.Lock()
	defer m.g.pubMu.Unlock()
	evs, err := m.g.markets[m.port].Cancel(ctx, good, cmd)
	if err == nil {
		m.g.publishLocked(ctx, m.port, good, evs)
	}
	return evs, err
}

func (m publishingMarket) Depth(good domain.Asset, n int) (bids, asks []domain.DepthLevel, err error) {
	return m.g.markets[m.port].Depth(good, n)
}

func (m publishingMarket) Remaining(good domain.Asset, id uint64) int64 {
	return m.g.markets[m.port].Remaining(good, id)
}

// bucket is a token bucket refilled at rate per second up to burst.
type bucket struct {
	rate, burst, tokens float64
	last                time.Time
}

func newBucket(rate, burst float64, now time.Time) *bucket {
	return &bucket{rate: rate, burst: burst, tokens: burst, last: now}
}

func (b *bucket) take(now time.Time) bool {
	b.tokens = min(b.burst, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// clientIP is the key hellos are rate-limited by: the trusted proxy header
// when configured and holding a valid IP, else the TCP peer address. IPv6
// addresses are reduced to their /64, since one host can hold a whole /64
// and would otherwise get 2^64 buckets.
func (g *Gateway) clientIP(r *http.Request) string {
	if h := g.cfg.ClientIPHeader; h != "" {
		if ip := net.ParseIP(strings.TrimSpace(r.Header.Get(h))); ip != nil {
			return bucketKey(ip)
		}
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip != nil {
		return bucketKey(ip)
	}
	return host
}

func bucketKey(ip net.IP) string {
	if ip.To4() != nil {
		return ip.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String()
}
