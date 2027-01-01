package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Posting moves Amount of Asset into (positive) or out of (negative) Account.
type Posting struct {
	Account AccountID
	Asset   Asset
	Amount  int64
}

// BalanceKey identifies one balance: an account's holding of one asset.
type BalanceKey struct {
	Account AccountID
	Asset   Asset
}

func (k BalanceKey) less(o BalanceKey) bool {
	if k.Account != o.Account {
		return k.Account < o.Account
	}
	return k.Asset < o.Asset
}

// JournalEntry is one atomic, balanced set of postings.
//
// IdempotencyKey makes posting safe to retry. Keys are derived by the server
// from the actor and the command (for example "fill:kaveri:RICE:42"), never
// taken raw from a client. The key is not part of the fingerprint. A rejected
// entry is not recorded, so its key may be used again.
type JournalEntry struct {
	IdempotencyKey string
	Kind           string
	Postings       []Posting
}

// Entry kinds. Each kind restricts which accounts it may touch; see
// checkKind.
const (
	EntryMint    = "mint"
	EntryTrade   = "trade"
	EntryHold    = "hold"
	EntryRelease = "release"
	EntryLoad    = "load"
	EntryUnload  = "unload"
	EntryLoot    = "loot"
	EntryFee     = "fee"
	EntryPayout  = "payout"
)

var knownKinds = map[string]bool{EntryMint: true, EntryTrade: true, EntryHold: true, EntryRelease: true,
	EntryLoad: true, EntryUnload: true, EntryLoot: true,
	EntryFee: true, EntryPayout: true}

// MaxPostings caps the size of a single entry.
const MaxPostings = 64

// parsed is a posting with its account already parsed.
type parsed struct {
	Posting
	acct Account
}

// Validate checks that the entry is well formed, touches each balance at most
// once, balances per asset, and respects its kind's shape. The verdict does
// not depend on posting order.
func (e JournalEntry) Validate() error {
	_, err := e.validate()
	return err
}

func (e JournalEntry) validate() ([]parsed, error) {
	if e.IdempotencyKey == "" || len(e.IdempotencyKey) > 200 {
		return nil, fmt.Errorf("%w: idempotency key must be 1-200 bytes", ErrInvalidEntry)
	}
	if !knownKinds[e.Kind] {
		return nil, fmt.Errorf("%w: unknown kind %q", ErrInvalidEntry, e.Kind)
	}
	if len(e.Postings) < 2 || len(e.Postings) > MaxPostings {
		return nil, fmt.Errorf("%w: needs 2-%d postings, got %d", ErrInvalidEntry, MaxPostings, len(e.Postings))
	}
	ps := make([]parsed, 0, len(e.Postings))
	seen := make(map[BalanceKey]bool, len(e.Postings))
	for _, p := range e.sorted() {
		acct, err := ParseAccount(p.Account)
		if err != nil {
			return nil, err
		}
		if err := p.Asset.Validate(); err != nil {
			return nil, err
		}
		if p.Amount == 0 || p.Amount == math.MinInt64 {
			return nil, fmt.Errorf("%w: amount %d to %s is not allowed", ErrInvalidEntry, p.Amount, p.Account)
		}
		k := BalanceKey{p.Account, p.Asset}
		if seen[k] {
			return nil, fmt.Errorf("%w: %s %s posted more than once", ErrInvalidEntry, p.Account, p.Asset)
		}
		seen[k] = true
		ps = append(ps, parsed{p, acct})
	}
	if err := e.checkBalanced(); err != nil {
		return nil, err
	}
	if err := e.checkKind(ps); err != nil {
		return nil, err
	}
	return ps, nil
}

// checkBalanced sums credits and debits per asset separately. Each partial
// sum is monotonic, so overflow detection does not depend on order.
func (e JournalEntry) checkBalanced() error {
	type sums struct{ in, out int64 }
	per := map[Asset]*sums{}
	for _, p := range e.sorted() {
		s := per[p.Asset]
		if s == nil {
			s = &sums{}
			per[p.Asset] = s
		}
		var ok bool
		if p.Amount > 0 {
			s.in, ok = addChecked(s.in, p.Amount)
		} else {
			s.out, ok = addChecked(s.out, p.Amount)
		}
		if !ok {
			return fmt.Errorf("%w: %s amounts overflow", ErrInvalidEntry, p.Asset)
		}
	}
	assets := make([]Asset, 0, len(per))
	for a := range per {
		assets = append(assets, a)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i] < assets[j] })
	for _, a := range assets {
		if s := per[a]; s.in+s.out != 0 {
			return fmt.Errorf("%w: %s credits %d, debits %d", ErrUnbalancedEntry, a, s.in, s.out)
		}
	}
	return nil
}

// checkKind enforces each kind's shape:
//
//   - mint: debits only system accounts, credits only player accounts.
//   - trade: see checkTrade.
//   - hold: one player's spendable account to the same player's hold
//     account at the same port.
//   - release: the reverse of hold.
//   - load and unload: see checkCargo.
//   - loot: see checkLoot.
//   - fee: one player pays coin out of one player account to system
//     sinks.
//   - payout: coin from one system account to one guild treasury.
func (e JournalEntry) checkKind(ps []parsed) error {
	bad := func(p parsed, why string) error {
		return fmt.Errorf("%w: %s entry cannot %s %s: %s", ErrInvalidEntry, e.Kind, verb(p.Posting), p.Account, why)
	}
	switch e.Kind {
	case EntryMint:
		for _, p := range ps {
			if p.Amount < 0 && p.acct.Kind != KindSystem {
				return bad(p, "only system accounts fund a mint")
			}
			if p.Amount > 0 && p.acct.Kind != KindPlayer {
				return bad(p, "mints credit player accounts only")
			}
		}
	case EntryTrade:
		return e.checkTrade(ps)
	case EntryLoad, EntryUnload:
		return e.checkCargo(ps)
	case EntryLoot:
		return e.checkLoot(ps)
	case EntryFee, EntryPayout:
		return e.checkTransfer(ps)
	case EntryHold, EntryRelease:
		from, to := KindPlayer, KindHold
		if e.Kind == EntryRelease {
			from, to = KindHold, KindPlayer
		}
		for _, p := range ps {
			want := to
			if p.Amount < 0 {
				want = from
			}
			if p.acct.Kind != want {
				return bad(p, "wrong account kind")
			}
			if p.acct.Port != ps[0].acct.Port || p.acct.Owner != ps[0].acct.Owner {
				return bad(p, "holds stay with one player at one port")
			}
		}
	}
	return nil
}

// checkTrade requires the shape of one fill: exactly two players at one
// port swap coin for exactly one good. Each player only pays out of their own
// spendable or hold account, only receives into their spendable account,
// and pays one asset while receiving the other.
func (e JournalEntry) checkTrade(ps []parsed) error {
	fail := func(why string) error { return fmt.Errorf("%w: trade %s", ErrInvalidEntry, why) }
	// A trade may carry the port's tax: one coin credit to the port's tax
	// sink, paid out of what the seller receives.
	var rest []parsed
	var tax *parsed
	for i := range ps {
		if ps[i].acct.Kind == KindSystem {
			if tax != nil {
				return fail("pays tax once")
			}
			tax = &ps[i]
			continue
		}
		rest = append(rest, ps[i])
	}
	if len(rest) == 0 {
		return fail("touches only player and hold accounts")
	}
	ps = rest
	port := ps[0].acct.Port
	if tax != nil && (tax.Account != TaxSink(port) || tax.Asset != Coin || tax.Amount < 0) {
		return fail("pays tax in coin to its port's tax sink only")
	}
	var owners []string
	var good Asset
	for _, p := range ps {
		// Defense in depth: the port and direction checks below already
		// reject every entry this would, but the message is clearer.
		if p.acct.Kind != KindPlayer && p.acct.Kind != KindHold {
			return fail("touches only player and hold accounts")
		}
		if p.acct.Port != port {
			return fail("settles within one port")
		}
		if p.Amount > 0 && p.acct.Kind != KindPlayer {
			return fail("credits player accounts only")
		}
		if p.Asset != Coin {
			if good != "" && good != p.Asset {
				return fail("swaps coin for exactly one good")
			}
			good = p.Asset
		}
		if !slices.Contains(owners, p.acct.Owner) {
			owners = append(owners, p.acct.Owner)
		}
	}
	if good == "" { // defense in depth: the per-player check rejects these too
		return fail("swaps coin for exactly one good")
	}
	if len(owners) != 2 {
		return fail("is between exactly two players")
	}
	if tax != nil {
		// The cap is a ledger rule, not only a service setting: tax is at
		// most MaxTaxBps of the coin the buyer pays (TaxOn avoids overflow).
		var paid int64
		for _, p := range ps {
			if p.Asset == Coin && p.Amount < 0 {
				paid -= p.Amount
			}
		}
		if tax.Amount > TaxOn(paid, MaxTaxBps) {
			return fail(fmt.Sprintf("tax %d is over %d bps of %d", tax.Amount, MaxTaxBps, paid))
		}
	}
	for _, o := range owners {
		var coinSign, goodSign int
		for _, p := range ps {
			if p.acct.Owner != o {
				continue
			}
			sign := 1
			if p.Amount < 0 {
				sign = -1
			}
			dst := &coinSign
			if p.Asset != Coin {
				dst = &goodSign
			}
			if *dst != 0 && *dst != sign {
				return fail("cannot both pay and receive one asset for one player")
			}
			*dst = sign
		}
		if coinSign == 0 || goodSign == 0 || coinSign == goodSign {
			return fail("must have each player pay one asset and receive the other")
		}
	}
	return nil
}

// checkCargo requires that a load moves assets from exactly one player
// account into exactly one cargo account of the same player, and an unload
// the reverse. A load may also pay an escort fee in coin to EscortSink, so
// hiring guards and loading are one atomic entry. Only caravan accounts
// load; band accounts fill through loot and empty through unload. Which
// port a caravan may load or unload at is the world's rule, not the
// ledger's; the ledger only guarantees cargo never changes hands this way.
func (e JournalEntry) checkCargo(ps []parsed) error {
	fail := func(why string) error { return fmt.Errorf("%w: %s %s", ErrInvalidEntry, e.Kind, why) }
	from, to := KindPlayer, KindCargo
	if e.Kind == EntryUnload {
		from, to = KindCargo, KindPlayer
	}
	var src, dst AccountID
	owner := ""
	for _, p := range ps {
		if e.Kind == EntryLoad && p.Account == EscortSink && p.Asset == Coin && p.Amount > 0 {
			continue // the escort fee, paid in coin by the loading player
		}
		want, side := to, &dst
		if p.Amount < 0 {
			want, side = from, &src
		}
		if p.acct.Kind != want {
			return fail(fmt.Sprintf("cannot %s %s: wrong account kind", verb(p.Posting), p.Account))
		}
		if *side != "" && *side != p.Account {
			return fail("moves between exactly two accounts")
		}
		*side = p.Account
		if owner == "" {
			owner = p.acct.Owner
		}
		if p.acct.Owner != owner {
			return fail("stays with one player")
		}
		// Only caravans load; a band's cargo comes from loot alone (it
		// may still unload at a port when it docks).
		if e.Kind == EntryLoad && p.acct.Kind == KindCargo && !strings.HasPrefix(p.acct.Caravan, CaravanIDPrefix) {
			return fail("loads caravans only")
		}
	}
	if src == "" || dst == "" {
		return fail("moves cargo between a port and a caravan")
	}
	return nil
}

// checkLoot requires that a raid moves goods from exactly one caravan's
// cargo into exactly one other player's cargo (the raiding band's). Loot
// never touches port accounts, coin or the raider's own caravans: the
// source id must be a caravan's and the destination a band's (see
// CaravanIDPrefix and BandIDPrefix).
func (e JournalEntry) checkLoot(ps []parsed) error {
	fail := func(why string) error { return fmt.Errorf("%w: loot %s", ErrInvalidEntry, why) }
	var src, dst *parsed
	for i := range ps {
		p := &ps[i]
		if p.acct.Kind != KindCargo {
			return fail("moves cargo to cargo only")
		}
		if p.Asset == Coin {
			return fail("takes goods only")
		}
		side := &dst
		if p.Amount < 0 {
			side = &src
		}
		if *side != nil && (*side).Account != p.Account {
			return fail("moves between exactly two accounts")
		}
		*side = p
	}
	if src.acct.Owner == dst.acct.Owner {
		return fail("is between two players")
	}
	if !strings.HasPrefix(src.acct.Caravan, CaravanIDPrefix) || !strings.HasPrefix(dst.acct.Caravan, BandIDPrefix) {
		return fail("moves from a caravan to a band")
	}
	return nil
}

// checkTransfer enforces fee and payout shapes: coin only, from exactly
// one account to accounts of one kind.
func (e JournalEntry) checkTransfer(ps []parsed) error {
	fail := func(why string) error { return fmt.Errorf("%w: %s %s", ErrInvalidEntry, e.Kind, why) }
	from, to := KindPlayer, KindSystem
	if e.Kind == EntryPayout {
		from, to = KindSystem, KindGuild
	}
	var src, dst AccountID
	for _, p := range ps {
		if p.Asset != Coin {
			return fail("moves coin only")
		}
		want := to
		if p.Amount < 0 {
			want = from
			if src != "" && src != p.Account {
				return fail("has one payer")
			}
			src = p.Account
		} else {
			if e.Kind == EntryPayout && dst != "" && dst != p.Account {
				return fail("pays one guild")
			}
			dst = p.Account
		}
		if p.acct.Kind != want {
			return fail(fmt.Sprintf("cannot %s %s: wrong account kind", verb(p.Posting), p.Account))
		}
		// Every credit of a fee lands in a sink of spent coin, never the
		// mint, the one account allowed to go negative.
		if e.Kind == EntryFee && p.Amount > 0 && p.Account != StakeSink && p.Account != EscortSink && !IsTaxSink(p.Account) {
			return fail("pays into the stake, escort or a tax sink only")
		}
	}
	// A payout spends only collected tax (it has one payer, src).
	if e.Kind == EntryPayout && !IsTaxSink(src) {
		return fail("pays out of a port's tax sink only")
	}
	return nil
}

func verb(p Posting) string {
	if p.Amount < 0 {
		return "debit"
	}
	return "credit"
}

// sorted returns the postings ordered by balance key, then amount.
func (e JournalEntry) sorted() []Posting {
	ps := append([]Posting(nil), e.Postings...)
	sort.Slice(ps, func(i, j int) bool {
		ki, kj := BalanceKey{ps[i].Account, ps[i].Asset}, BalanceKey{ps[j].Account, ps[j].Asset}
		if ki != kj {
			return ki.less(kj)
		}
		return ps[i].Amount < ps[j].Amount
	})
	return ps
}

// Fingerprint is a canonical hash of the entry's kind and postings, used to
// tell an honest retry from a reused idempotency key. Every field is length
// prefixed, so no choice of strings can make two different payloads encode
// the same; the posting count is redundant with that but kept as a framing
// check. Posting order does not matter.
func (e JournalEntry) Fingerprint() string {
	var b []byte
	field := func(s string) {
		b = strconv.AppendInt(b, int64(len(s)), 10)
		b = append(b, ':')
		b = append(b, s...)
	}
	field(e.Kind)
	b = strconv.AppendInt(b, int64(len(e.Postings)), 10)
	b = append(b, ';')
	for _, p := range e.sorted() {
		field(string(p.Account))
		field(string(p.Asset))
		field(strconv.FormatInt(p.Amount, 10))
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Replay decides what to do when e's idempotency key is already committed
// with fingerprint stored: the same payload is a replay, anything else is a
// conflict.
func (e JournalEntry) Replay(stored string) (bool, error) {
	if stored == e.Fingerprint() {
		return true, nil
	}
	return false, fmt.Errorf("%w: %q", ErrIdempotencyConflict, e.IdempotencyKey)
}

// Keys returns the distinct balances the entry touches, sorted so that
// callers lock them in a stable order.
func (e JournalEntry) Keys() []BalanceKey {
	seen := map[BalanceKey]bool{}
	var keys []BalanceKey
	for _, p := range e.Postings {
		k := BalanceKey{p.Account, p.Asset}
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].less(keys[j]) })
	return keys
}

// Apply validates e and returns the balances after applying it to current,
// which must hold the current value of every key in e.Keys() (missing keys
// count as zero). Only the final balances are checked: an entry is rejected
// if any account that may not go negative would end negative.
func (e JournalEntry) Apply(current map[BalanceKey]int64) (map[BalanceKey]int64, error) {
	ps, err := e.validate()
	if err != nil {
		return nil, err
	}
	// validate guarantees one posting per key, so each balance gets exactly
	// one addition and the result is order independent.
	next := make(map[BalanceKey]int64, len(ps))
	for _, p := range ps {
		k := BalanceKey{p.Account, p.Asset}
		v, ok := addChecked(current[k], p.Amount)
		if !ok {
			return nil, fmt.Errorf("%w: balance overflow on %s %s", ErrInvalidEntry, k.Account, k.Asset)
		}
		if v < 0 && !p.acct.MayGoNegative() {
			return nil, fmt.Errorf("%w: %s would hold %d %s", ErrInsufficientFunds, k.Account, v, k.Asset)
		}
		next[k] = v
	}
	return next, nil
}

// Delta is one balance change of a validated entry. MayGoNegative says
// whether the balance's account may end below zero.
type Delta struct {
	Key           BalanceKey
	Amount        int64
	MayGoNegative bool
}

// Deltas validates e and returns its balance changes sorted by key.
func (e JournalEntry) Deltas() ([]Delta, error) {
	ps, err := e.validate()
	if err != nil {
		return nil, err
	}
	out := make([]Delta, len(ps))
	for i, p := range ps {
		out[i] = Delta{Key: BalanceKey{p.Account, p.Asset}, Amount: p.Amount, MayGoNegative: p.acct.MayGoNegative()}
	}
	return out, nil
}

func addChecked(a, b int64) (int64, bool) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, false
	}
	return s, true
}

// Transfer builds a two-posting entry moving amount (> 0) of asset from one
// account to another. The result still needs Validate for kind rules.
func Transfer(key, kind string, from, to AccountID, asset Asset, amount int64) (JournalEntry, error) {
	if amount <= 0 {
		return JournalEntry{}, fmt.Errorf("%w: transfer amount must be positive, got %d", ErrInvalidEntry, amount)
	}
	return JournalEntry{
		IdempotencyKey: key,
		Kind:           kind,
		Postings: []Posting{
			{Account: from, Asset: asset, Amount: -amount},
			{Account: to, Asset: asset, Amount: amount},
		},
	}, nil
}

// Fill describes one match: buyer pays Coin cowries for Qty units of Good
// at Port; the seller receives Coin minus Tax, and Tax goes to the port's
// tax sink. The From*Hold flags say whether each side pays out of its
// order reservation or its spendable balance.
type Fill struct {
	Port           string
	Buyer, Seller  string
	Good           Asset
	Qty, Coin      int64
	Tax            int64 // coin to the port's tax sink, out of the seller's proceeds
	BuyerFromHold  bool
	SellerFromHold bool
}

// Entry builds the four-posting trade entry for f.
func (f Fill) Entry(key string) (JournalEntry, error) {
	if f.Qty <= 0 || f.Coin <= 0 {
		return JournalEntry{}, fmt.Errorf("%w: fill needs positive qty and coin, got %d and %d", ErrInvalidEntry, f.Qty, f.Coin)
	}
	if f.Tax < 0 || f.Tax >= f.Coin {
		return JournalEntry{}, fmt.Errorf("%w: tax %d must be below the fill's %d coin", ErrInvalidEntry, f.Tax, f.Coin)
	}
	src := func(owner string, hold bool) AccountID {
		if hold {
			return HoldAccount(f.Port, owner)
		}
		return PlayerAccount(f.Port, owner)
	}
	e := JournalEntry{
		IdempotencyKey: key,
		Kind:           EntryTrade,
		Postings: []Posting{
			{Account: src(f.Buyer, f.BuyerFromHold), Asset: Coin, Amount: -f.Coin},
			{Account: PlayerAccount(f.Port, f.Seller), Asset: Coin, Amount: f.Coin - f.Tax},
			{Account: src(f.Seller, f.SellerFromHold), Asset: f.Good, Amount: -f.Qty},
			{Account: PlayerAccount(f.Port, f.Buyer), Asset: f.Good, Amount: f.Qty},
		},
	}
	if f.Tax > 0 {
		e.Postings = append(e.Postings, Posting{Account: TaxSink(f.Port), Asset: Coin, Amount: f.Tax})
	}
	return e, e.Validate()
}

// EscortSink is where escort fees go.
var EscortSink = SystemAccount("escorts")

// WithEscortFee adds an escort fee of coin, paid by the loading player, to
// a load entry.
func (e JournalEntry) WithEscortFee(port, player string, coin int64) (JournalEntry, error) {
	if e.Kind != EntryLoad || coin <= 0 {
		return JournalEntry{}, fmt.Errorf("%w: escort fee needs a load and a positive fee", ErrInvalidEntry)
	}
	ps := append([]Posting(nil), e.Postings...)
	from := PlayerAccount(port, player)
	merged := false
	for i := range ps {
		if ps[i].Account == from && ps[i].Asset == Coin {
			ps[i].Amount -= coin // also loading coin: one posting per balance
			merged = true
		}
	}
	if !merged {
		ps = append(ps, Posting{from, Coin, -coin})
	}
	e.Postings = append(ps, Posting{EscortSink, Coin, coin})
	return e, e.Validate()
}

// CargoEntry builds the load (onto the caravan at port) or unload (off it at
// port) entry moving goods between player's account at port and the
// caravan's cargo account. kind is EntryLoad or EntryUnload.
func CargoEntry(key, kind, port, player, caravan string, goods map[Asset]int64) (JournalEntry, error) {
	from, to := PlayerAccount(port, player), CargoAccount(player, caravan)
	if kind == EntryUnload {
		from, to = to, from
	}
	assets := make([]Asset, 0, len(goods))
	for a := range goods {
		assets = append(assets, a)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i] < assets[j] })
	e := JournalEntry{IdempotencyKey: key, Kind: kind}
	for _, a := range assets {
		n := goods[a]
		if n <= 0 {
			return JournalEntry{}, fmt.Errorf("%w: %s amount must be positive, got %d", ErrInvalidEntry, a, n)
		}
		e.Postings = append(e.Postings, Posting{from, a, -n}, Posting{to, a, n})
	}
	return e, e.Validate()
}

// LootEntry builds the entry moving loot from the victim's caravan cargo
// to the raider's band cargo.
func LootEntry(key, victim, caravan, raider, band string, loot map[Asset]int64) (JournalEntry, error) {
	assets := make([]Asset, 0, len(loot))
	for a := range loot {
		assets = append(assets, a)
	}
	sort.Slice(assets, func(i, j int) bool { return assets[i] < assets[j] })
	e := JournalEntry{IdempotencyKey: key, Kind: EntryLoot}
	for _, a := range assets {
		n := loot[a]
		if n <= 0 {
			return JournalEntry{}, fmt.Errorf("%w: %s loot must be positive, got %d", ErrInvalidEntry, a, n)
		}
		e.Postings = append(e.Postings, Posting{CargoAccount(victim, caravan), a, -n}, Posting{CargoAccount(raider, band), a, n})
	}
	return e, e.Validate()
}
