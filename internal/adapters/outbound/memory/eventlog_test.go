package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/eventlogcontract"
)

func TestEventLogContract(t *testing.T) {
	eventlogcontract.Run(t, func(*testing.T) eventlogcontract.Log { return &memory.EventLog{} })
}
