package domain

import (
	"fmt"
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

// JournalEntry is one atomic, balanced set of postings. IdempotencyKey makes
// posting it safe to retry.
type JournalEntry struct {
	IdempotencyKey string
	Kind           string
	Postings       []Posting
}

// Entry kinds.
const (
	EntryMint    = "mint"
	EntryTrade   = "trade"
	EntryHold    = "hold"
	EntryRelease = "release"
)

// MaxPostings caps the size of a single entry.
const MaxPostings = 64

// Validate checks that the entry is well formed and balances per asset.
func (e JournalEntry) Validate() error {
	if e.IdempotencyKey == "" || len(e.IdempotencyKey) > 200 {
		return fmt.Errorf("%w: idempotency key must be 1-200 bytes", ErrInvalidEntry)
	}
	if e.Kind == "" {
		return fmt.Errorf("%w: kind is required", ErrInvalidEntry)
	}
	if len(e.Postings) < 2 || len(e.Postings) > MaxPostings {
		return fmt.Errorf("%w: needs 2-%d postings, got %d", ErrInvalidEntry, MaxPostings, len(e.Postings))
	}
	sums := map[Asset]int64{}
	for _, p := range e.Postings {
		if err := p.Account.Validate(); err != nil {
			return err
		}
		if err := p.Asset.Validate(); err != nil {
			return err
		}
		if p.Amount == 0 {
			return fmt.Errorf("%w: zero posting to %s", ErrInvalidEntry, p.Account)
		}
		next, ok := addChecked(sums[p.Asset], p.Amount)
		if !ok {
			return fmt.Errorf("%w: amount overflow", ErrInvalidEntry)
		}
		sums[p.Asset] = next
	}
	for a, s := range sums {
		if s != 0 {
			return fmt.Errorf("%w: %s sums to %d", ErrUnbalancedEntry, a, s)
		}
	}
	return nil
}

// Fingerprint is a canonical encoding of the entry's payload, used to tell an
// honest retry from a reused idempotency key. Posting order does not matter.
func (e JournalEntry) Fingerprint() string {
	ps := make([]string, len(e.Postings))
	for i, p := range e.Postings {
		ps[i] = string(p.Account) + "|" + string(p.Asset) + "|" + strconv.FormatInt(p.Amount, 10)
	}
	sort.Strings(ps)
	return e.Kind + "\n" + strings.Join(ps, "\n")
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
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Account != keys[j].Account {
			return keys[i].Account < keys[j].Account
		}
		return keys[i].Asset < keys[j].Asset
	})
	return keys
}

// Apply returns the balances after applying e to current, which must hold the
// current value of every key in e.Keys() (missing keys count as zero). It
// rejects the entry if any account that may not go negative would.
func (e JournalEntry) Apply(current map[BalanceKey]int64) (map[BalanceKey]int64, error) {
	next := make(map[BalanceKey]int64, len(current))
	for _, k := range e.Keys() {
		next[k] = current[k]
	}
	for _, p := range e.Postings {
		k := BalanceKey{p.Account, p.Asset}
		v, ok := addChecked(next[k], p.Amount)
		if !ok {
			return nil, fmt.Errorf("%w: balance overflow on %s %s", ErrInvalidEntry, k.Account, k.Asset)
		}
		next[k] = v
	}
	for _, k := range e.Keys() {
		if next[k] < 0 && !k.Account.MayGoNegative() {
			return nil, fmt.Errorf("%w: %s would hold %d %s", ErrInsufficientFunds, k.Account, next[k], k.Asset)
		}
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

// Transfer builds a two-posting entry moving amount of asset from one account
// to another.
func Transfer(key, kind string, from, to AccountID, asset Asset, amount int64) JournalEntry {
	return JournalEntry{
		IdempotencyKey: key,
		Kind:           kind,
		Postings: []Posting{
			{Account: from, Asset: asset, Amount: -amount},
			{Account: to, Asset: asset, Amount: amount},
		},
	}
}
