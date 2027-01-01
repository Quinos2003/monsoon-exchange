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
//	MONSOON_BOTS          "off" stops the liquidity bots from trading (their
//	                      names stay reserved)
package main

import (
	"bytes"
	"context"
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
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ws"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/postgres"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Port is the single P1 port.
const Port = "kaveri"

// Starting purses.
const (
	startingCoins = 1_000 * domain.CowriesPerCoin
	startingGoods = 50
	botCoins      = 1_000_000 * domain.CowriesPerCoin
	botGoods      = 20_000
	botInterval   = time.Second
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
	handler  http.Handler
	gateway  *ws.Gateway
	exchange *service.Exchange
	ledger   *service.Ledger
	bots     []bots.Bot
	close    func()
}

func build(ctx context.Context, cfg config, log *slog.Logger) (*app, error) {
	var store ports.LedgerStore = memory.NewLedgerStore()
	var epochs ports.EpochStore = &memory.EpochStore{}
	var playerStore ports.PlayerStore = &memory.PlayerStore{}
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
		playerStore = postgres.NewPlayerStore(pool)
	}
	ledger := service.NewLedger(store)
	goods := domain.Goods()
	// Open takes the port's epoch and returns every hold left by a previous
	// run: orders are round-scoped. The event log is in memory (audit and
	// replay checks within this epoch).
	exchange, err := service.Open(ctx, Port, ledger, &memory.EventLog{}, epochs, goods)
	if err != nil {
		closeFn()
		return nil, fmt.Errorf("open exchange: %w", err)
	}
	poolClose := closeFn
	closeFn = func() { exchange.Close(); poolClose() }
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
	players := service.NewPlayers(playerStore, ledger, Port, purse, maxPlayers+botCount(goods))
	gwCfg := cfg.gateway
	gwCfg.OriginPatterns = cfg.origins
	gw := ws.New(exchange, ledger, players, goods, gwCfg, log)
	botList, err := newBots(ctx, gw.Market(), ledger, playerStore, goods, log)
	if err != nil {
		closeFn()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /ws", gw)
	// healthz is cheap: the process answers and the exchange still holds
	// its epoch lease. Reconciliation runs on a timer in run, not here.
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := exchange.Alive(r.Context()); err != nil {
			http.Error(w, "exchange not live", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return &app{handler: mux, gateway: gw, exchange: exchange, ledger: ledger, bots: botList, close: closeFn}, nil
}

// botSecretHash is the stored hash of every bot: 32 zero bytes. No known
// secret hashes to it, so nobody can log in as a bot, and it marks a name
// as a bot's, so a restart can tell its own bots from players who took a
// bot name first.
var botSecretHash = make([]byte, 32)

// newBots reserves the bot names in the player store (before the server
// accepts anyone, so players cannot claim them), funds each bot once and
// returns one market maker per good and two takers. They trade through the
// gateway's publishing market so clients see their orders. A bot name that
// a player already holds (say, registered before this version reserved
// the names) is skipped with an error log: that player is never funded or
// driven as a bot.
func newBots(ctx context.Context, market ws.Market, ledger *service.Ledger, store ports.PlayerStore, goods []domain.Asset, log *slog.Logger) ([]bots.Bot, error) {
	purse := service.Purse{domain.Coin: botCoins}
	for _, g := range goods {
		purse[g] = botGoods
	}
	// fund reserves and funds name, reporting false if a player holds it.
	fund := func(name string) (bool, error) {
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
		return true, service.MintPurse(ctx, ledger, Port, "bots:"+Port, "bots:"+name, name, purse)
	}
	var out []bots.Bot
	for i, g := range goods {
		name := "mm-" + strings.ToLower(string(g))
		if ok, err := fund(name); err != nil {
			return nil, err
		} else if ok {
			out = append(out, bots.NewMarketMaker(market, name, g, bots.FairPrices[g], uint64(i+1)))
		}
	}
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("taker-%d", i)
		if ok, err := fund(name); err != nil {
			return nil, err
		} else if ok {
			out = append(out, bots.NewTaker(market, name, goods, uint64(100+i)))
		}
	}
	return out, nil
}

// botCount is how many bot names newBots reserves. The player cap adds it
// because bots are rows in the player store; if it changes (a new good),
// the cap for people on an existing database shifts by the difference.
func botCount(goods []domain.Asset) int { return len(goods) + 2 }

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
	// then close the exchange and the database.
	defer a.close()
	defer a.gateway.Shutdown()
	// Runs before the two defers above (LIFO) on every return path,
	// including a failed listen.
	stopLoops := startLoops(ctx, a, cfg.bots, log)
	defer func() {
		if !stopLoops(5 * time.Second) {
			log.Warn("bots still stepping at shutdown")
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

// startLoops runs the reconciliation loop and, if enabled, the bots on a
// context of their own. The returned stop cancels them and waits up to
// timeout for both to return, reporting whether they did. A bot step in
// flight settles in the ledger even after cancel, so stop must return
// before the exchange and the database close.
func startLoops(ctx context.Context, a *app, runBots bool, log *slog.Logger) (stop func(timeout time.Duration) bool) {
	loops, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() { reconcileLoop(loops, a.ledger, reconcileEvery, log) })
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
