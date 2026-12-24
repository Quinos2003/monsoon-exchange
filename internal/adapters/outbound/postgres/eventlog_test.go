package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/eventlogcontract"
)

func TestEventLogContract(t *testing.T) {
	eventlogcontract.Run(t, func(t *testing.T) eventlogcontract.Log { return NewEventLog(testPool(t)) })
}

func TestEventLogIsAppendOnly(t *testing.T) {
	pool := testPool(t)
	ctx := context.Background()
	c := domain.CancelOrder{Player: "asha", OrderID: 1}
	if err := NewEventLog(pool).Append(ctx, ports.MarketRecord{Port: "kaveri", Epoch: 1, Good: domain.Rice, Cancel: &c}); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{`UPDATE market_records SET epoch = 2`, `DELETE FROM market_records`, `TRUNCATE market_records`} {
		if _, err := pool.Exec(ctx, stmt); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", stmt, err)
		}
	}
}
