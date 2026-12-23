package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/ledgercontract"
)

func TestLedgerStoreContract(t *testing.T) {
	ledgercontract.Run(t, func(t *testing.T) ledgercontract.Harness {
		s := memory.NewLedgerStore()
		return ledgercontract.Harness{Store: s, Corrupt: s.Corrupt, FailNextAppend: s.FailNextAppend, JournalLen: s.JournalLen}
	})
}
