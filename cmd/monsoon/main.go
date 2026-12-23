// Command monsoon is the composition root: it wires adapters into the core
// services and serves the WebSocket gateway.
//
// Environment:
//
//	MONSOON_ADDR          listen address (default :8080)
//	DATABASE_URL          Postgres URL; in-memory ledger when unset
//	MONSOON_ORIGINS       comma-separated allowed browser origins (host patterns)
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

type config struct {
	addr        string
	databaseURL string
	origins     []string
}

func configFromEnv() config {
	c := config{addr: os.Getenv("MONSOON_ADDR"), databaseURL: os.Getenv("DATABASE_URL")}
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
	close    func()
}

func build(ctx context.Context, cfg config, log *slog.Logger) (*app, error) {
	var store ports.LedgerStore = memory.NewLedgerStore()
	var epochs ports.EpochStore = &memory.EpochStore{}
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
	purse := map[domain.Asset]int64{}
	for _, g := range goods {
		purse[g] = startingGoods
	}
	faucet := service.NewFaucet(ledger, Port, startingCoins, purse)
	gw := ws.New(exchange, ledger, faucet, goods, ws.Config{OriginPatterns: cfg.origins}, log)

	mux := http.NewServeMux()
	mux.Handle("GET /ws", gw)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := ledger.Reconcile(r.Context()); err != nil {
			http.Error(w, "ledger out of balance", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	return &app{handler: mux, exchange: exchange, ledger: ledger, close: closeFn}, nil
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
