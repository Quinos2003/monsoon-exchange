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
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/inbound/ws"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/postgres"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Port is the single P1 port.
const Port = "kaveri"

// Starting purse for new players.
const (
	startingCoins = 1_000 * domain.CowriesPerCoin
	startingGoods = 50
)

const defaultMaxPlayers = 1000

type config struct {
	addr        string
	databaseURL string
	origins     []string
	faucet      bool
	maxPlayers  int
	gateway     ws.Config
}

func configFromEnv() (config, error) {
	c := config{addr: os.Getenv("MONSOON_ADDR"), databaseURL: os.Getenv("DATABASE_URL"),
		faucet: os.Getenv("MONSOON_FAUCET") == "1", maxPlayers: defaultMaxPlayers}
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
	players := service.NewPlayers(playerStore, ledger, Port, purse, maxPlayers)
	gwCfg := cfg.gateway
	gwCfg.OriginPatterns = cfg.origins
	gw := ws.New(exchange, ledger, players, goods, gwCfg, log)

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
	return &app{handler: mux, gateway: gw, exchange: exchange, ledger: ledger, close: closeFn}, nil
}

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
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	go reconcileLoop(ctx, a.ledger, reconcileEvery, log)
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
