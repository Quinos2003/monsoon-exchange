package memory_test

import (
	"context"
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

func TestEventLogCopiesAndFilters(t *testing.T) {
	var l memory.EventLog
	cmd := domain.CancelOrder{Player: "asha", OrderID: 1}
	evs := []domain.Event{{Seq: 1, Kind: domain.EvRejected}}
	if err := l.Append(context.Background(), ports.MarketRecord{Good: domain.Rice, Cancel: &cmd, Events: evs}); err != nil {
		t.Fatal(err)
	}
	_ = l.Append(context.Background(), ports.MarketRecord{Good: domain.Salt, Cancel: &cmd})
	evs[0].Seq, cmd.OrderID = 99, 99
	got := l.Records("RICE")
	if len(got) != 1 || got[0].Events[0].Seq != 1 || got[0].Cancel.OrderID != 1 {
		t.Fatalf("records aliased caller data: %+v", got)
	}
}
