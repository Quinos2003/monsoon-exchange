package service

import (
	"context"
	"fmt"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

// Faucet gives each new player a starting purse at a port, once. The grant
// is a mint keyed by player and asset, so calling it again is a replay.
type Faucet struct {
	ledger ports.Ledger
	port   string
	grant  []domain.Posting // template: Account is ignored
}

// NewFaucet grants coins (in cowries) and goods to each new player.
func NewFaucet(ledger ports.Ledger, port string, coins int64, goods map[domain.Asset]int64) *Faucet {
	f := &Faucet{ledger: ledger, port: port}
	f.grant = append(f.grant, domain.Posting{Asset: domain.Coin, Amount: coins})
	for _, g := range domain.Goods() { // fixed order, not map order
		if n := goods[g]; n > 0 {
			f.grant = append(f.grant, domain.Posting{Asset: g, Amount: n})
		}
	}
	return f
}

// Grant ensures player has received the starting purse.
func (f *Faucet) Grant(ctx context.Context, player string) error {
	if !domain.ValidName(player) || player == domain.ReservedPlayer {
		return fmt.Errorf("%w: player %q", domain.ErrInvalidAccount, player)
	}
	for _, g := range f.grant {
		e, err := domain.Transfer(fmt.Sprintf("grant:%s:%s", player, g.Asset), domain.EntryMint,
			domain.Mint, domain.PlayerAccount(f.port, player), g.Asset, g.Amount)
		if err != nil {
			return err
		}
		if _, err := f.ledger.Post(ctx, "faucet:"+f.port, e); err != nil {
			return err
		}
	}
	return nil
}
