package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/exchangecontract"
)

func TestExchangeContract(t *testing.T) {
	exchangecontract.Run(t, func(t *testing.T) exchangecontract.Harness {
		epochs := &memory.EpochStore{}
		return exchangecontract.Harness{Store: memory.NewLedgerStore(), Epochs: epochs, RevokeLease: epochs.Revoke}
	})
}
