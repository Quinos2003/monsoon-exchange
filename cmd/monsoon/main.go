// Command monsoon is the composition root: it wires adapters into the core
// services and serves the WebSocket gateway.
//
// Environment:
//
//	MONSOON_ADDR          listen address (default :8080)
//	DATABASE_URL          Postgres URL; in-memory ledger when unset
//	MONSOON_ORIGINS       comma-separated allowed browser origins (host patterns)
//	MONSOON_BOTS          "off" disables the liquidity bots
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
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

type config struct {
	addr        string
	databaseURL string
	origins     []string
	bots        bool
}

func configFromEnv() config {
	c := config{addr: os.Getenv("MONSOON_ADDR"), databaseURL: os.Getenv("DATABASE_URL"),
		bots: os.Getenv("MONSOON_BOTS") != "off"}
	if c.addr == "" {
		c.addr = ":8080"
	}
	for _, o := range strings.Split(os.Getenv("MONSOON_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			c.origins = append(c.origins, o)
		}
	}
	return c
}

// app is the wired server.
type app struct {
	handler  http.Handler
	exchange *service.Exchange
	ledger   *service.Ledger
	bots     []bots.Bot
	close    func()
}

func build(ctx context.Context, cfg config, log *slog.Logger) (*app, error) {
	var store ports.LedgerStore = memory.NewLedgerStore()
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
		store, closeFn = postgres.NewLedgerStore(pool), pool.Close
	}
	ledger := service.NewLedger(store)
	goods := domain.Goods()
	// The event log is in memory for now; books are not recovered on
	// restart.
	exchange, err := service.NewExchange(Port, ledger, &memory.EventLog{}, goods)
	if err != nil {
		closeFn()
		return nil, err
	}
	// Books start empty, so any hold left from a previous run is orphaned.
	holds, err := ledger.Holds(ctx, Port)
	if err == nil {
		err = exchange.ReleaseOrphanHolds(ctx, holds, time.Now().UTC().Format("20060102T150405.000000000"))
	}
	if err != nil {
		closeFn()
		return nil, fmt.Errorf("release orphan holds: %w", err)
	}
	purse := map[domain.Asset]int64{}
	for _, g := range goods {
		purse[g] = startingGoods
	}
	faucet := service.NewFaucet(ledger, Port, startingCoins, purse)
	gw := ws.New(exchange, ledger, faucet, goods, ws.Config{OriginPatterns: cfg.origins}, log)
	botList, err := newBots(ctx, gw.Market(), ledger, goods)
	if err != nil {
		closeFn()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("GET /ws", gw)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := ledger.Reconcile(r.Context()); err != nil {
			http.Error(w, "ledger out of balance", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return &app{handler: mux, exchange: exchange, ledger: ledger, bots: botList, close: closeFn}, nil
}

// newBots funds and returns one market maker per good and two takers. They
// trade through the gateway's publishing market so clients see their
// orders.
func newBots(ctx context.Context, market ws.Market, ledger *service.Ledger, goods []domain.Asset) ([]bots.Bot, error) {
	purse := map[domain.Asset]int64{}
	for _, g := range goods {
		purse[g] = botGoods
	}
	faucet := service.NewFaucet(ledger, Port, botCoins, purse)
	var out []bots.Bot
	for i, g := range goods {
		name := "mm-" + strings.ToLower(string(g))
		if err := faucet.Grant(ctx, name); err != nil {
			return nil, err
		}
		out = append(out, bots.NewMarketMaker(market, name, g, bots.FairPrices[g], uint64(i+1)))
	}
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("taker-%d", i)
		if err := faucet.Grant(ctx, name); err != nil {
			return nil, err
		}
		out = append(out, bots.NewTaker(market, name, goods, uint64(100+i)))
	}
	return out, nil
}

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, configFromEnv(), log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cfg config, log *slog.Logger) error {
	a, err := build(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer a.close()
	srv := &http.Server{Addr: cfg.addr, Handler: a.handler, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	if cfg.bots {
		go bots.Run(ctx, botInterval, log, a.bots...)
	}
	log.Info("listening", "addr", cfg.addr, "port", Port, "postgres", cfg.databaseURL != "")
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
