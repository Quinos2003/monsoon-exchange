package postgres

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/bandcontract"
)

func TestBandStoreContract(t *testing.T) {
	bandcontract.Run(t, func(t *testing.T) ports.BandStore { return NewBandStore(testPool(t)) })
}
