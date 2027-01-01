package memory_test

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/adapters/outbound/memory"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/guildcontract"
)

func TestGuildStoreContract(t *testing.T) {
	guildcontract.Run(t, func(*testing.T) ports.GuildStore { return &memory.GuildStore{} })
}
