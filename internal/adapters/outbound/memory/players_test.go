package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/playercontract"
)

func TestPlayerStoreContract(t *testing.T) {
	playercontract.Run(t, func(*testing.T) ports.PlayerStore { return &memory.PlayerStore{} })
}
