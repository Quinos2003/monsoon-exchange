package postgres

import (
	"testing"

	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/testkit/guildcontract"
)

func TestGuildStoreContract(t *testing.T) {
	guildcontract.Run(t, func(t *testing.T) ports.GuildStore { return NewGuildStore(testPool(t)) })
}
