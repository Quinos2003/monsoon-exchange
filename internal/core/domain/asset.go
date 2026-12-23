package domain

import "fmt"

// Asset identifies something that can be held in a ledger account: the coin
// currency or a tradeable good.
type Asset string

// Coin is the currency. Coin amounts are in minor units (cowries); 100
// cowries make one coin.
const Coin Asset = "COIN"

// CowriesPerCoin is the number of minor units in one coin.
const CowriesPerCoin int64 = 100

// Goods traded on the coast. Goods are counted in whole units.
const (
	Rice   Asset = "RICE"
	Jute   Asset = "JUTE"
	Salt   Asset = "SALT"
	Fish   Asset = "FISH"
	Timber Asset = "TIMBER"
	Pepper Asset = "PEPPER"
	Iron   Asset = "IRON"
	Copper Asset = "COPPER"
	Cloth  Asset = "CLOTH"
	Indigo Asset = "INDIGO"
)

var knownAssets = map[Asset]bool{
	Coin: true, Rice: true, Jute: true, Salt: true, Fish: true, Timber: true,
	Pepper: true, Iron: true, Copper: true, Cloth: true, Indigo: true,
}

// Goods returns every tradeable good in a fixed order.
func Goods() []Asset {
	return []Asset{Rice, Jute, Salt, Fish, Timber, Pepper, Iron, Copper, Cloth, Indigo}
}

// Validate reports whether a is a known asset.
func (a Asset) Validate() error {
	if !knownAssets[a] {
		return fmt.Errorf("%w: %q", ErrUnknownAsset, string(a))
	}
	return nil
}
