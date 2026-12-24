package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// TripStore implements ports.TripStore on the trips table. Caravan ids are
// "c" followed by the row's serial id, so they are never reused.
type TripStore struct {
	pool *pgxpool.Pool
}

var _ ports.TripStore = (*TripStore)(nil)

// NewTripStore returns a store using pool. Run Migrate first.
func NewTripStore(pool *pgxpool.Pool) *TripStore { return &TripStore{pool: pool} }

type pointRow struct {
	X int64 `json:"x"`
	Y int64 `json:"y"`
}

func caravanID(id int64) string { return "c" + strconv.FormatInt(id, 10) }

func rowID(caravan string) (int64, bool) {
	n, err := strconv.ParseInt(strings.TrimPrefix(caravan, "c"), 10, 64)
	return n, err == nil && strings.HasPrefix(caravan, "c")
}

// Create implements ports.TripStore.
func (s *TripStore) Create(ctx context.Context, t domain.Trip) (string, error) {
	path := make([]pointRow, len(t.Route.Path))
	for i, p := range t.Route.Path {
		path[i] = pointRow{p.X, p.Y}
	}
	cargo := map[string]int64{}
	for a, n := range t.Cargo {
		cargo[string(a)] = n
	}
	pathJSON, err := json.Marshal(path)
	if err != nil {
		return "", err
	}
	cargoJSON, err := json.Marshal(cargo)
	if err != nil {
		return "", err
	}
	var id int64
	err = s.pool.QueryRow(ctx, `INSERT INTO trips (owner, route_from, route_to, sea, path, depart, speed, cargo, escorts, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'loading') RETURNING id`,
		t.Owner, t.Route.From, t.Route.To, t.Route.Sea, pathJSON, t.Depart, t.Speed, cargoJSON, t.Escorts).Scan(&id)
	if err != nil {
		return "", err
	}
	return caravanID(id), nil
}

// SetStatus implements ports.TripStore.
func (s *TripStore) SetStatus(ctx context.Context, caravan string, status ports.TripStatus) error {
	id, ok := rowID(caravan)
	if !ok {
		return fmt.Errorf("%w: %s", ports.ErrUnknownTrip, caravan)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE trips SET status = $2 WHERE id = $1`, id, string(status))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: %s", ports.ErrUnknownTrip, caravan)
	}
	return nil
}

// Active implements ports.TripStore.
func (s *TripStore) Active(ctx context.Context) ([]ports.TripRecord, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, owner, route_from, route_to, sea, path, depart, speed, cargo, escorts, status
		FROM trips WHERE status IN ('loading', 'travelling') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ports.TripRecord
	for rows.Next() {
		var (
			id                  int64
			t                   domain.Trip
			pathJSON, cargoJSON []byte
			status              string
		)
		if err := rows.Scan(&id, &t.Owner, &t.Route.From, &t.Route.To, &t.Route.Sea, &pathJSON,
			&t.Depart, &t.Speed, &cargoJSON, &t.Escorts, &status); err != nil {
			return nil, err
		}
		var path []pointRow
		var cargo map[string]int64
		if err := json.Unmarshal(pathJSON, &path); err != nil {
			return nil, fmt.Errorf("trip %d path: %w", id, err)
		}
		if err := json.Unmarshal(cargoJSON, &cargo); err != nil {
			return nil, fmt.Errorf("trip %d cargo: %w", id, err)
		}
		t.Caravan = caravanID(id)
		for _, p := range path {
			t.Route.Path = append(t.Route.Path, domain.Point{X: p.X, Y: p.Y})
		}
		t.Cargo = map[domain.Asset]int64{}
		for a, n := range cargo {
			t.Cargo[domain.Asset(a)] = n
		}
		out = append(out, ports.TripRecord{Trip: t, Status: ports.TripStatus(status)})
	}
	return out, rows.Err()
}
