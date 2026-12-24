package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/tripcontract"
)

func TestTripStoreContract(t *testing.T) {
	tripcontract.Run(t, func(*testing.T) ports.TripStore { return &memory.TripStore{} })
}
