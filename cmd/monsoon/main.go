// Command monsoon is the composition root: it wires adapters into the core
// services and serves the WebSocket gateway.
//
// Environment:
//
//	MONSOON_ADDR          listen address (default 127.0.0.1:8080; a warning is
//	                      logged for non-loopback addresses)
//	DATABASE_URL          Postgres URL; in-memory stores when unset
//	MONSOON_ORIGINS       comma-separated allowed browser origins as host
//	                      patterns (e.g. "play.example.com"); unset allows
//	                      same-origin only. Never use "*": any site could then
//	                      drive a player's session.
//	MONSOON_FAUCET        "1" grants new players a starting purse; off otherwise
//	MONSOON_MAX_PLAYERS   cap on registered players (default 1000)
//	MONSOON_CLIENT_IP_HEADER  header a trusted proxy sets to the client IP
//	                      (Fly-Client-IP on Fly); hello limits use it
//	MONSOON_BOTS          "off" stops the liquidity bots from trading (their
//	                      names stay reserved)
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/bots"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ticker"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ws"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/postgres"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Port is the home port: new players start here.
const Port = "kaveri"

// Starting purses.
const (
	startingCoins = 1_000 * domain.CowriesPerCoin
	startingGoods = 50
	botCoins      = 1_000_000 * domain.CowriesPerCoin
	botGoods      = 20_000
	botInterval   = time.Second
	botRequote    = 5 // market makers requote every 5 steps
)

const defaultMaxPlayers = 1000

type config struct {
	addr        string
	databaseURL string
	origins     []string
	faucet      bool
	maxPlayers  int
	bots        bool
	gateway     ws.Config
}

func configFromEnv() (config, error) {
	c := config{addr: os.Getenv("MONSOON_ADDR"), databaseURL: os.Getenv("DATABASE_URL"),
		faucet: os.Getenv("MONSOON_FAUCET") == "1", maxPlayers: defaultMaxPlayers,
		bots: os.Getenv("MONSOON_BOTS") != "off"}
	if c.addr == "" {
		c.addr = "127.0.0.1:8080"
	}
	for _, o := range strings.Split(os.Getenv("MONSOON_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			c.origins = append(c.origins, o)
		}
	}
	c.gateway.ClientIPHeader = strings.TrimSpace(os.Getenv("MONSOON_CLIENT_IP_HEADER"))
	if v := os.Getenv("MONSOON_MAX_PLAYERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return c, fmt.Errorf("MONSOON_MAX_PLAYERS=%q: want a positive integer", v)
		}
		c.maxPlayers = n
	}
	return c, nil
}

// warnings lists risky settings to log at startup.
func (c config) warnings() []string {
	var w []string
	if !loopback(c.addr) {
		w = append(w, "listening on a non-loopback address "+c.addr+"; put it behind TLS")
	}
	for _, o := range c.origins {
		if strings.Contains(o, "*") {
			w = append(w, "MONSOON_ORIGINS contains "+strconv.Quote(o)+"; matching sites can drive players' sessions")
		}
	}
	if c.faucet {
		w = append(w, "MONSOON_FAUCET=1: every new player is granted a starting purse")
	}
	if h := c.gateway.ClientIPHeader; h != "" {
		w = append(w, "MONSOON_CLIENT_IP_HEADER="+strconv.Quote(h)+": hello limits trust this header; only safe behind a proxy that sets it")
	}
	return w
}

func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// app is the wired server.
type app struct {
	handler   http.Handler
	gateway   *ws.Gateway
	world     *service.World
	guilds    *service.Guilds
	exchanges map[string]*service.Exchange
	ledger    *service.Ledger
	bots      []bots.Bot
	close     func()
}

func build(ctx context.Context, cfg config, log *slog.Logger) (*app, error) {
	var store ports.LedgerStore = memory.NewLedgerStore()
	var epochs ports.EpochStore = &memory.EpochStore{}
	var playerStore ports.PlayerStore = &memory.PlayerStore{}
	var trips ports.TripStore = &memory.TripStore{}
	var bands ports.BandStore = &memory.BandStore{}
	var guildStore ports.GuildStore = &memory.GuildStore{}
	closeFn := func() {}
	if cfg.databaseURL != "" {
		pool, err := pgxpool.New(ctx, cfg.databaseURL)
		if err != nil {
			return nil, fmt.Errorf("connect postgres: %w", err)
		}
		if err := postgres.Migrate(ctx, pool); err != nil {
			pool.Close()
			return nil, fmt.Errorf("migrate: %w", err)
		}
		store, epochs, closeFn = postgres.NewLedgerStore(pool), postgres.NewEpochStore(pool), pool.Close
		playerStore, trips, bands = postgres.NewPlayerStore(pool), postgres.NewTripStore(pool), postgres.NewBandStore(pool)
		guildStore = postgres.NewGuildStore(pool)
	}
	ledger := service.NewLedger(store)
	goods := domain.Goods()
	coast := domain.Coast()
	// Open takes each port's epoch and returns every hold left by a
	// previous run: orders are round-scoped. The event log is in memory
	// (audit and replay checks within this epoch).
	exchanges := map[string]*service.Exchange{}
	var markets []ws.Market
	poolClose := closeFn
	closeFn = func() {
		for _, x := range exchanges {
			x.Close()
		}
		poolClose()
	}
	for _, port := range coast.PortNames() {
		x, err := openWhenFree(ctx, leaseWait, time.Sleep, func() (*service.Exchange, error) {
			return service.Open(ctx, port, ledger, &memory.EventLog{}, epochs, goods)
		})
		if err != nil {
			closeFn()
			return nil, fmt.Errorf("open exchange %s: %w", port, err)
		}
		exchanges[port] = x
		markets = append(markets, x)
	}
	if coast.PortNames()[0] != Port {
		closeFn()
		return nil, fmt.Errorf("home port %s must be the map's first port", Port)
	}
	var purse service.Purse
	if cfg.faucet {
		purse = service.Purse{domain.Coin: startingCoins}
		for _, g := range goods {
			purse[g] = startingGoods
		}
	}
	maxPlayers := cfg.maxPlayers
	if maxPlayers <= 0 {
		maxPlayers = defaultMaxPlayers
	}
	// Bots are rows in the player store too; the cap is for people.
	players := service.NewPlayers(playerStore, ledger, Port, purse, maxPlayers+botCount(coast, goods))
	gwCfg := cfg.gateway
	gwCfg.OriginPatterns = cfg.origins
	gw := ws.New(markets, ledger, players, goods, gwCfg, log)
	// The world resumes stored trips at the current tick: caravans that
	// arrived while the server was down unload on the first tick.
	world, err := service.NewWorld(coast, ledger, trips)
	if err == nil {
		err = enableRaids(world, bands)
		if err == nil {
			err = restoreWorld(ctx, world, ticker.TickAt(time.Now()), log)
		}
	}
	if err != nil {
		closeFn()
		return nil, fmt.Errorf("world: %w", err)
	}
	gw.AttachWorld(world)
	guilds, err := service.NewGuilds(ctx, guildStore, ledger, coast)
	if err != nil {
		closeFn()
		return nil, fmt.Errorf("guilds: %w", err)
	}
	for _, x := range exchanges {
		x.SetTaxPolicy(guilds)
	}
	gw.AttachGuilds(guilds, world.Now)
	botList, err := newBots(ctx, gw.Market, coast, ledger, playerStore, goods, log)
	if err != nil {
		closeFn()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /ws", gw)
	// healthz is cheap: the process answers and every exchange still holds
	// its epoch lease. Reconciliation runs on a timer in run, not here.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		for _, x := range exchanges {
			if err := x.Alive(r.Context()); err != nil {
				http.Error(w, "exchange not live", http.StatusServiceUnavailable)
				return
			}
		}
		fmt.Fprintln(w, "ok")
	})
	return &app{handler: mux, gateway: gw, world: world, guilds: guilds, exchanges: exchanges, ledger: ledger, bots: botList, close: closeFn}, nil
}

// botSecretHash is the stored hash of every bot: 32 zero bytes. No known
// secret hashes to it, so nobody can log in as a bot, and it marks a name
// as a bot's, so a restart can tell its own bots from players who took a
// bot name first.
var botSecretHash = make([]byte, 32)

// newBots reserves the bot names in the player store (before the server
// accepts anyone, so players cannot claim them), funds each bot once at its
// port and returns, per port, a market maker per good quoting around that
// port's fair price plus a taker. They trade through the gateway's
// publishing markets so clients see their orders. A bot name that a player
// already holds (say, registered before this version reserved the names) is
// skipped with an error log: that player is never funded or driven as a bot.
func newBots(ctx context.Context, marketAt func(port string) ws.Market, world domain.World, ledger *service.Ledger, store ports.PlayerStore, goods []domain.Asset, log *slog.Logger) ([]bots.Bot, error) {
	purse := service.Purse{domain.Coin: botCoins}
	for _, g := range goods {
		purse[g] = botGoods
	}
	// fund reserves and funds name at port, reporting false if a player
	// holds the name.
	fund := func(port, name string) (bool, error) {
		err := store.Register(ctx, name, botSecretHash, math.MaxInt)
		if errors.Is(err, ports.ErrPlayerExists) {
			hash, _, herr := store.SecretHash(ctx, name)
			if herr != nil {
				return false, fmt.Errorf("check bot %s: %w", name, herr)
			}
			if !bytes.Equal(hash, botSecretHash) {
				log.Error("bot name held by a player; bot not started", "bot", name)
				return false, nil
			}
		} else if err != nil {
			return false, fmt.Errorf("reserve bot %s: %w", name, err)
		}
		return true, service.MintPurse(ctx, ledger, port, "bots:"+port, "bots:"+name, name, purse)
	}
	var out []bots.Bot
	seed := uint64(0)
	for _, port := range world.PortNames() {
		market := marketAt(port)
		for _, g := range goods {
			seed++
			name := "mm-" + port + "-" + strings.ToLower(string(g))
			if ok, err := fund(port, name); err != nil {
				return nil, err
			} else if ok {
				mm := bots.NewMarketMaker(market, name, g, bots.PortFair(port, g), seed)
				// Spread requotes over the cycle instead of every maker
				// cancelling and reposting on the same tick.
				mm.Levels, mm.Every, mm.Phase = 2, botRequote, int(seed%botRequote)
				mm.Factor = func() int64 {
					season, _ := domain.SeasonAt(ticker.TickAt(time.Now()))
					return season.PricePct(g)
				}
				out = append(out, mm)
			}
		}
		name := "taker-" + port
		if ok, err := fund(port, name); err != nil {
			return nil, err
		} else if ok {
			out = append(out, bots.NewTaker(market, name, goods, 100+seed))
		}
	}
	return out, nil
}

// botCount is how many bot names newBots reserves. The player cap adds it
// because bots are rows in the player store; if it changes (a new good or
// port), the cap for people on an existing database shifts by the
// difference.
func botCount(world domain.World, goods []domain.Asset) int {
	return len(world.Ports) * (len(goods) + 1)
}

// seasonalWorld ticks the world and, when a season begins, pays out port
// taxes and tells every client once. SeasonTick keeps reporting a new
// season on each tick until every payout succeeded, so the announcement
// is tracked here. Only the ticker calls Tick.
type seasonalWorld struct {
	world interface {
		Tick(ctx context.Context, tick int64) (service.Frame, error)
	}
	guilds interface {
		SeasonTick(ctx context.Context, tick int64) (domain.Season, bool, error)
	}
	gw        interface{ PublishRealm() }
	announced int64 // start tick of the season last announced
	nextTry   int64 // after a failed season tick, the next tick to try again
}

func (s *seasonalWorld) Tick(ctx context.Context, tick int64) (service.Frame, error) {
	f, err := s.world.Tick(ctx, tick)
	if tick < s.nextTry {
		return f, err // a failing payout retries about once a second, not at 20 Hz
	}
	_, began, serr := s.guilds.SeasonTick(ctx, tick)
	s.nextTry = 0
	if serr != nil {
		s.nextTry = tick + domain.TicksPerSecond
	}
	if _, start := domain.SeasonAt(tick); began && start != s.announced {
		s.announced = start
		s.gw.PublishRealm()
	}
	return f, errors.Join(err, serr)
}

// framePublishEvery sends clients every 2nd world tick (10 Hz).
const framePublishEvery = 2

// reconcileEvery is how often the ledger is checked for drift.
const reconcileEvery = time.Minute

// reconcileLoop logs ledger drift until ctx ends.
func reconcileLoop(ctx context.Context, ledger *service.Ledger, every time.Duration, log *slog.Logger) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := ledger.Reconcile(ctx); err != nil && ctx.Err() == nil {
				log.Error("ledger reconciliation failed", "err", err)
			}
		}
	}
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := configFromEnv()
	if err == nil {
		err = run(ctx, cfg, log)
	}
	if err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, log *slog.Logger) error {
	for _, w := range cfg.warnings() {
		log.Warn(w)
	}
	a, err := build(ctx, cfg, log)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: cfg.addr, Handler: a.handler, ReadHeaderTimeout: 5 * time.Second}
	// Shutdown order: stop accepting, end WebSocket sessions (GoingAway),
	// stop the background loops, then close the exchanges and the database.
	defer a.close()
	defer a.gateway.Shutdown()
	// Runs before the two defers above (LIFO) on every return path,
	// including a failed listen.
	stopLoops := startLoops(ctx, a, cfg.bots, log)
	defer func() {
		if !stopLoops(5 * time.Second) {
			log.Warn("background loops still running at shutdown")
		}
	}()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", cfg.addr, "port", Port, "postgres", cfg.databaseURL != "", "faucet", cfg.faucet)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// halted reports errors that stop a bot for good.
func halted(err error) bool { return errors.Is(err, service.ErrHalted) }

// startLoops runs the reconciliation loop, the world ticker and, if
// enabled, the bots on a context of their own. The returned stop cancels
// them and waits up to timeout for all to return, reporting whether they
// did. A bot step or a world tick in flight settles in the ledger even
// after cancel, so stop must return before the exchanges and the database
// close.
func startLoops(ctx context.Context, a *app, runBots bool, log *slog.Logger) (stop func(timeout time.Duration) bool) {
	loops, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { reconcileLoop(loops, a.ledger, reconcileEvery, log) })
	season := &seasonalWorld{world: a.world, guilds: a.guilds, gw: a.gateway, announced: -1}
	wg.Go(func() { ticker.Run(loops, season, a.gateway, framePublishEvery, time.Now, log) })
	if runBots {
		wg.Go(func() { bots.Run(loops, botInterval, log, halted, a.bots...) })
	}
	return func(timeout time.Duration) bool {
		cancel()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
			return true
		case <-time.After(timeout):
			return false
		}
	}
}

// restoreWorld resumes stored trips at tick. Only an unreadable trip or
// band store stops the boot: records that were skipped or queued for retry are logged
// and the rest are served, so one bad row cannot keep the server down.
func restoreWorld(ctx context.Context, world *service.World, tick int64, log *slog.Logger) error {
	err := world.Restore(ctx, tick)
	if err != nil && !errors.Is(err, service.ErrTripStoreUnavailable) && !errors.Is(err, service.ErrBandStoreUnavailable) {
		log.Error("world restore", "err", err)
		return nil
	}
	return err
}

// enableRaids turns raids on with a fresh secret seed from crypto/rand.
// The seed stays in memory: it is never logged or sent, and a new one per
// start is fine because raid outcomes live in loot entries, not in rolls
// recomputed later. An unusable seed refuses to start raids at all rather
// than roll predictably.
func enableRaids(world *service.World, bands ports.BandStore) error {
	seed := make([]byte, 32)
	if _, err := rand.Read(seed); err != nil {
		return fmt.Errorf("raid seed: %w", err)
	}
	return world.EnableRaids(bands, seed)
}

// leaseWait is how long boot waits for a port's lease held by a previous
// process, for example one killed mid-shutdown whose database session has
// not yet been noticed as dead.
const leaseWait = time.Minute

// openWhenFree retries open while the port is busy, every two seconds up
// to wait, so a restart after a hard kill waits for the old lease instead
// of exiting into a crash loop. Any other error returns at once.
func openWhenFree(ctx context.Context, wait time.Duration, sleep func(time.Duration), open func() (*service.Exchange, error)) (*service.Exchange, error) {
	const every = 2 * time.Second
	for waited := time.Duration(0); ; waited += every {
		x, err := open()
		if !errors.Is(err, ports.ErrPortBusy) || waited >= wait || ctx.Err() != nil {
			return x, err
		}
		sleep(every)
	}
}
