package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/tripcontract"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/worldcontract"
)

func TestTripStoreContract(t *testing.T) {
	tripcontract.Run(t, func(*testing.T) ports.TripStore { return &memory.TripStore{} })
}

func TestWorldContract(t *testing.T) {
	worldcontract.Run(t, func(*testing.T) (ports.LedgerStore, ports.TripStore) {
		return memory.NewLedgerStore(), &memory.TripStore{}
	})
}
