package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strconv"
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
)

var knownKinds = map[string]bool{EntryMint: true, EntryTrade: true, EntryHold: true, EntryRelease: true}

// MaxPostings caps the size of a single entry.
const MaxPostings = 64

// Validate checks that the entry is well formed, touches each balance at most
// once, balances per asset, and respects its kind's account rules. The verdict
// does not depend on posting order.
func (e JournalEntry) Validate() error {
	if e.IdempotencyKey == "" || len(e.IdempotencyKey) > 200 {
		return fmt.Errorf("%w: idempotency key must be 1-200 bytes", ErrInvalidEntry)
	}
	if !knownKinds[e.Kind] {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidEntry, e.Kind)
	}
	if len(e.Postings) < 2 || len(e.Postings) > MaxPostings {
		return fmt.Errorf("%w: needs 2-%d postings, got %d", ErrInvalidEntry, MaxPostings, len(e.Postings))
	}
	seen := make(map[BalanceKey]bool, len(e.Postings))
	for _, p := range e.sorted() {
		if err := p.Account.Validate(); err != nil {
			return err
		}
		if err := p.Asset.Validate(); err != nil {
			return err
		}
		if p.Amount == 0 || p.Amount == math.MinInt64 {
			return fmt.Errorf("%w: amount %d to %s is not allowed", ErrInvalidEntry, p.Amount, p.Account)
		}
		k := BalanceKey{p.Account, p.Asset}
		if seen[k] {
			return fmt.Errorf("%w: %s %s posted more than once", ErrInvalidEntry, p.Account, p.Asset)
		}
		seen[k] = true
	}
	if err := e.checkBalanced(); err != nil {
		return err
	}
	return e.checkKind()
}

// checkBalanced sums credits and debits per asset separately. Each partial
// sum is monotonic, so overflow detection does not depend on order.
func (e JournalEntry) checkBalanced() error {
	type sums struct{ in, out int64 }
	per := map[Asset]*sums{}
	for _, p := range e.Postings {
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
			return fmt.Errorf("%w: %s credits %d, debits %d", ErrUnbalancedEntry, a, s.in, -s.out)
		}
	}
	return nil
}

// checkKind enforces which accounts each kind may touch:
//
//   - mint: debits only system accounts, credits only player accounts.
//   - trade: player and hold accounts of one port; credits only player
//     accounts (fills are paid from holds or spendable balances).
//   - hold: one player's spendable account to the same player's hold
//     account at the same port.
//   - release: the reverse of hold.
func (e JournalEntry) checkKind() error {
	bad := func(p Posting, why string) error {
		return fmt.Errorf("%w: %s entry cannot %s %s: %s", ErrInvalidEntry, e.Kind, verb(p), p.Account, why)
	}
	ps := e.sorted()
	switch e.Kind {
	case EntryMint:
		for _, p := range ps {
			if p.Amount < 0 && p.Account.Kind() != KindSystem {
				return bad(p, "only system accounts fund a mint")
			}
			if p.Amount > 0 && p.Account.Kind() != KindPlayer {
				return bad(p, "mints credit player accounts only")
			}
		}
	case EntryTrade:
		port := ps[0].Account.Port()
		for _, p := range ps {
			k := p.Account.Kind()
			if k != KindPlayer && k != KindHold {
				return bad(p, "trades touch player and hold accounts only")
			}
			if p.Account.Port() != port {
				return bad(p, "trades settle within one port")
			}
			if p.Amount > 0 && k != KindPlayer {
				return bad(p, "trades credit player accounts only")
			}
		}
	case EntryHold, EntryRelease:
		from, to := KindPlayer, KindHold
		if e.Kind == EntryRelease {
			from, to = KindHold, KindPlayer
		}
		port, owner := ps[0].Account.Port(), ps[0].Account.Owner()
		for _, p := range ps {
			want := to
			if p.Amount < 0 {
				want = from
			}
			if p.Account.Kind() != want {
				return bad(p, "wrong account kind")
			}
			if p.Account.Port() != port || p.Account.Owner() != owner {
				return bad(p, "holds stay with one player at one port")
			}
		}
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
// the same. Posting order does not matter.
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
	if err := e.Validate(); err != nil {
		return nil, err
	}
	// Validate guarantees one posting per key, so each balance gets exactly
	// one addition and the result is order independent.
	next := make(map[BalanceKey]int64, len(e.Postings))
	for _, p := range e.sorted() {
		k := BalanceKey{p.Account, p.Asset}
		v, ok := addChecked(current[k], p.Amount)
		if !ok {
			return nil, fmt.Errorf("%w: balance overflow on %s %s", ErrInvalidEntry, k.Account, k.Asset)
		}
		if v < 0 && !k.Account.MayGoNegative() {
			return nil, fmt.Errorf("%w: %s would hold %d %s", ErrInsufficientFunds, k.Account, v, k.Asset)
		}
		next[k] = v
	}
	return next, nil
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
