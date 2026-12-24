package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/bandcontract"
)

func TestBandStoreContract(t *testing.T) {
	bandcontract.Run(t, func(*testing.T) ports.BandStore { return &memory.BandStore{} })
}
