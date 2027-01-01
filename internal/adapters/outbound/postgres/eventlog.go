package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// EventLog implements ports.EventLog and ports.EventLogReader on the
// append-only market_records table. Rows hold the command and events as
// JSON in the row types below, whose field names are fixed independently
// of the domain structs so renaming a Go field cannot break old rows.
type EventLog struct {
	pool *pgxpool.Pool
}

var (
	_ ports.EventLog       = (*EventLog)(nil)
	_ ports.EventLogReader = (*EventLog)(nil)
)

// NewEventLog returns a log using pool. Run Migrate first.
func NewEventLog(pool *pgxpool.Pool) *EventLog { return &EventLog{pool: pool} }

type placeRow struct {
	Player        string `json:"player"`
	ClientOrderID string `json:"coid"`
	Side          uint8  `json:"side"`
	Type          uint8  `json:"type"`
	Price         int64  `json:"price"`
	Qty           int64  `json:"qty"`
	Budget        int64  `json:"budget"`
}

type cancelRow struct {
	Player  string `json:"player"`
	OrderID uint64 `json:"orderId"`
}

type commandRow struct {
	Place  *placeRow  `json:"place,omitempty"`
	Cancel *cancelRow `json:"cancel,omitempty"`
}

type eventRow struct {
	Seq           uint64 `json:"seq"`
	Kind          uint8  `json:"kind"`
	OrderID       uint64 `json:"orderId"`
	Player        string `json:"player"`
	ClientOrderID string `json:"coid"`
	Side          uint8  `json:"side"`
	Type          uint8  `json:"type"`
	Price         int64  `json:"price"`
	Qty           int64  `json:"qty"`
	Reason        string `json:"reason"`
	Replayed      bool   `json:"replayed"`
	MakerOrderID  uint64 `json:"makerOrderId"`
	Maker         string `json:"maker"`
}

// Append implements ports.EventLog.
func (l *EventLog) Append(ctx context.Context, r ports.MarketRecord) error {
	var cmd commandRow
	switch {
	case r.Place != nil && r.Cancel == nil:
		p := r.Place
		cmd.Place = &placeRow{p.Player, p.ClientOrderID, uint8(p.Side), uint8(p.Type), p.Price, p.Qty, p.Budget}
	case r.Cancel != nil && r.Place == nil:
		cmd.Cancel = &cancelRow{r.Cancel.Player, r.Cancel.OrderID}
	default:
		return fmt.Errorf("market record needs exactly one command")
	}
	evs := make([]eventRow, len(r.Events))
	for i, e := range r.Events {
		evs[i] = eventRow{e.Seq, uint8(e.Kind), e.OrderID, e.Player, e.ClientOrderID, uint8(e.Side), uint8(e.Type),
			e.Price, e.Qty, e.Reason, e.Replayed, e.MakerOrderID, e.Maker}
	}
	cmdJSON, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	evJSON, err := json.Marshal(evs)
	if err != nil {
		return err
	}
	_, err = l.pool.Exec(ctx, `INSERT INTO market_records (port, epoch, good, command, events) VALUES ($1, $2, $3, $4, $5)`,
		r.Port, r.Epoch, string(r.Good), cmdJSON, evJSON)
	return err
}

// Records implements ports.EventLogReader. ORDER BY id is the contract
// (append order), not a nicety: without it Postgres may return rows in any
// order, and replay would fail even though tests happen to pass.
func (l *EventLog) Records(ctx context.Context, port string, epoch int64, good domain.Asset) ([]ports.MarketRecord, error) {
	rows, err := l.pool.Query(ctx, `SELECT command, events FROM market_records
		WHERE port = $1 AND epoch = $2 AND good = $3 ORDER BY id`, port, epoch, string(good))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.MarketRecord
	for rows.Next() {
		var cmdJSON, evJSON []byte
		if err := rows.Scan(&cmdJSON, &evJSON); err != nil {
			return nil, err
		}
		var cmd commandRow
		var evs []eventRow
		if err := json.Unmarshal(cmdJSON, &cmd); err != nil {
			return nil, fmt.Errorf("decode command: %w", err)
		}
		if err := json.Unmarshal(evJSON, &evs); err != nil {
			return nil, fmt.Errorf("decode events: %w", err)
		}
		rec := ports.MarketRecord{Port: port, Epoch: epoch, Good: good, Events: make([]domain.Event, len(evs))}
		if p := cmd.Place; p != nil {
			rec.Place = &domain.PlaceOrder{Player: p.Player, ClientOrderID: p.ClientOrderID, Side: domain.Side(p.Side),
				Type: domain.OrderType(p.Type), Price: p.Price, Qty: p.Qty, Budget: p.Budget}
		}
		if c := cmd.Cancel; c != nil {
			rec.Cancel = &domain.CancelOrder{Player: c.Player, OrderID: c.OrderID}
		}
		for i, e := range evs {
			rec.Events[i] = domain.Event{Seq: e.Seq, Kind: domain.EventKind(e.Kind), OrderID: e.OrderID, Player: e.Player,
				ClientOrderID: e.ClientOrderID, Side: domain.Side(e.Side), Type: domain.OrderType(e.Type), Price: e.Price,
				Qty: e.Qty, Reason: e.Reason, Replayed: e.Replayed, MakerOrderID: e.MakerOrderID, Maker: e.Maker}
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}
