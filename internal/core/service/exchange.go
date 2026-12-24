package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
)

var (
	// ErrUnknownGood rejects commands for goods without a book.
	ErrUnknownGood = errors.New("no market for good")
	// ErrHalted means a settlement failed after the engine had matched, so
	// engine and ledger may disagree. The exchange refuses further commands;
	// restarting it returns every hold to its owner.
	ErrHalted = errors.New("exchange halted")
	// ErrUnexpectedReplay means the ledger already had an entry under a key
	// this epoch should be using for the first time. Keys are scoped by
	// epoch and no recovery replays exist, so this is a bug or a second
	// process on the port; it is never treated as success.
	ErrUnexpectedReplay = errors.New("ledger replayed an entry the exchange expected to be new")
)

// settleAttempts bounds retries of a ledger post that failed with a
// transient error. Keys are unique per epoch, so retrying is safe.
const settleAttempts = 5

// reservation is the part of a player's hold account that backs one order.
// Holds are per player, so the exchange tracks them per order.
type reservation struct {
	player string
	asset  domain.Asset
	amount int64
}

// Exchange runs one port's books and settles every match through the
// ledger. Commands are serialised, so each book sees a single-threaded,
// deterministic command stream.
//
// Funds flow: placing an order first moves its maximum cost (limit buy:
// price*qty coin, market buy: budget, sell: qty goods) from the player's
// spendable account into their hold account. Fills pay from both sides'
// holds. When an order stops resting, or rests at a lower cost than was
// reserved (price improvement), the excess is released back.
//
// Lifetime: an Exchange owns its port for one epoch, taken from an
// EpochStore that allows one live exchange per port. Every ledger key is
// scoped by the epoch through the actor exchange:<port>:<epoch>. Orders do
// not survive a restart: Open returns every hold at the port to its owner
// before opening empty books.
type Exchange struct {
	port   string
	epoch  int64
	actor  string
	ledger ports.Ledger
	log    ports.EventLog
	lease  ports.EpochLease
	tax    ports.TaxPolicy // nil: untaxed

	mu       sync.Mutex
	books    map[domain.Asset]*domain.Book
	reserved map[orderRef]*reservation
	halted   error
}

type orderRef struct {
	good domain.Asset
	id   uint64
}

// Open takes a new epoch for port, releases every hold left at the port
// and opens an empty book for each good. Every command a book processes is
// appended to log, tagged with the epoch, before it is settled.
func Open(ctx context.Context, port string, ledger ports.Ledger, log ports.EventLog, epochs ports.EpochStore, goods []domain.Asset) (*Exchange, error) {
	books := map[domain.Asset]*domain.Book{}
	for _, g := range goods {
		b, err := domain.NewBook(port, g)
		if err != nil {
			return nil, err
		}
		books[g] = b
	}
	lease, err := epochs.Acquire(ctx, port)
	if err != nil {
		return nil, err
	}
	x := &Exchange{
		port:     port,
		epoch:    lease.Epoch,
		actor:    fmt.Sprintf("exchange:%s:%d", port, lease.Epoch),
		ledger:   ledger,
		log:      log,
		lease:    lease,
		books:    books,
		reserved: map[orderRef]*reservation{},
	}
	if err := x.releaseAllHolds(ctx); err != nil {
		lease.Release()
		return nil, fmt.Errorf("release holds at %s: %w", port, err)
	}
	return x, nil
}

// Close gives up the port. Open orders are abandoned; the next Open returns
// their holds.
func (x *Exchange) Close() { x.lease.Release() }

// Port returns the port this exchange serves.
func (x *Exchange) Port() string { return x.port }

// Epoch returns this exchange's epoch.
func (x *Exchange) Epoch() int64 { return x.epoch }

func (x *Exchange) releaseAllHolds(ctx context.Context) error {
	holds, err := x.ledger.Holds(ctx, x.port)
	if err != nil {
		return err
	}
	keys := make([]domain.BalanceKey, 0, len(holds))
	for k := range holds {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Account != keys[j].Account {
			return keys[i].Account < keys[j].Account
		}
		return keys[i].Asset < keys[j].Asset
	})
	for _, k := range keys {
		owner := k.Account.Owner()
		e, err := domain.Transfer(fmt.Sprintf("release-all:%s:%s", owner, k.Asset), domain.EntryRelease,
			k.Account, domain.PlayerAccount(x.port, owner), k.Asset, holds[k])
		if err != nil {
			return err
		}
		if err := x.post(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

// post writes e, retrying transient failures, and treats a replay as an
// error: every key this exchange writes must be new.
//
// Only ErrRetryable and ErrContention are retried: the store guarantees
// nothing committed. Errors with an unknown outcome (a lost connection) are
// not retried; with epoch-scoped keys a post that committed but was not
// acknowledged would come back Replayed and fail as ErrUnexpectedReplay
// anyway, so halting is the correct response. Worst case a post stalls for
// settleAttempts x the ledger's own attempts x the store's lock timeout
// (5 x 3 x 3s, about 45s on Postgres) while holding the exchange lock.
func (x *Exchange) post(ctx context.Context, e domain.JournalEntry) error {
	var err error
	for range settleAttempts {
		var r domain.Receipt
		r, err = x.ledger.Post(ctx, x.actor, e)
		if err == nil && r.Replayed {
			return fmt.Errorf("%w: %s", ErrUnexpectedReplay, e.IdempotencyKey)
		}
		if !errors.Is(err, ports.ErrRetryable) && !errors.Is(err, ErrContention) {
			return err
		}
	}
	return err
}

// book returns good's book after checking the exchange may still act: not
// halted and still the port's only exchange.
//
// The lease is checked here and again after the engine runs, before
// anything is settled. That makes each command safe but not exclusive: a
// lease can be lost between checks, and another process may then open the
// port. Even so no ledger entry is ever applied twice (keys are scoped by
// epoch) and the old exchange halts at its next check.
func (x *Exchange) book(ctx context.Context, good domain.Asset) (*domain.Book, error) {
	if x.halted != nil {
		return nil, fmt.Errorf("%w: %w", ErrHalted, x.halted)
	}
	if err := x.stillLeased(ctx); err != nil {
		return nil, err
	}
	b, ok := x.books[good]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownGood, good)
	}
	return b, nil
}

// Place reserves funds for cmd, runs it through good's book and settles the
// resulting trades. Only qty*price actually traded moves to sellers; the
// rest of a reservation is released.
//
// A resubmitted ClientOrderID goes straight to the engine, which replays
// the original acknowledgement or rejects a different command; nothing is
// reserved twice. Replayed events are for the caller only and must not be
// published. If the reservation fails for lack of funds the result is an
// unsequenced Rejected event with reason insufficient-funds and the engine
// never sees the command. Ledger work is not cancellable by ctx once begun.
//
// Events returned together with a non-nil error must not be published: the
// engine may have matched while settlement failed and the exchange halted.
func (x *Exchange) Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error) {
	ctx = context.WithoutCancel(ctx)
	x.mu.Lock()
	defer x.mu.Unlock()
	b, err := x.book(ctx, good)
	if err != nil {
		return nil, err
	}
	if b.Accepted(cmd.Player, cmd.ClientOrderID) {
		return b.Place(cmd), nil // replay or reuse rejection: nothing changed, nothing logged
	}
	if cmd.Validate() != nil {
		evs := b.Place(cmd) // the engine sequences the rejection
		return evs, x.record(ctx, ports.MarketRecord{Good: good, Place: &cmd, Events: evs})
	}
	asset, amount := good, cmd.Qty
	if cmd.Side == domain.Buy {
		asset, amount = domain.Coin, cmd.Budget
		if cmd.Type == domain.Limit {
			amount = cmd.Price * cmd.Qty
		}
	}
	hold, err := domain.Transfer(fmt.Sprintf("reserve:%s:%s:%s", good, cmd.Player, cmd.ClientOrderID),
		domain.EntryHold, domain.PlayerAccount(x.port, cmd.Player), domain.HoldAccount(x.port, cmd.Player), asset, amount)
	if err != nil {
		return nil, err
	}
	if err := x.post(ctx, hold); err != nil {
		if errors.Is(err, domain.ErrInsufficientFunds) {
			return []domain.Event{cmd.Rejection(domain.RejectFunds)}, nil
		}
		return nil, err
	}
	evs := b.Place(cmd)
	if evs[0].Kind != domain.EvAccepted {
		return evs, x.halt(fmt.Errorf("engine refused a validated new order: %v", evs[0]))
	}
	if err := x.record(ctx, ports.MarketRecord{Good: good, Place: &cmd, Events: evs}); err != nil {
		return evs, err
	}
	x.reserved[orderRef{good, evs[0].OrderID}] = &reservation{player: cmd.Player, asset: asset, amount: amount}
	if err := x.stillLeased(ctx); err != nil {
		return evs, err
	}
	return evs, x.settle(ctx, good, b, evs)
}

// Cancel cancels a resting order and releases its reservation. As with
// Place, events returned with a non-nil error must not be published.
func (x *Exchange) Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error) {
	ctx = context.WithoutCancel(ctx)
	x.mu.Lock()
	defer x.mu.Unlock()
	b, err := x.book(ctx, good)
	if err != nil {
		return nil, err
	}
	evs := b.Cancel(cmd)
	if err := x.record(ctx, ports.MarketRecord{Good: good, Cancel: &cmd, Events: evs}); err != nil {
		return evs, err
	}
	if err := x.stillLeased(ctx); err != nil {
		return evs, err
	}
	return evs, x.settle(ctx, good, b, evs)
}

// settle posts a fill for every trade, then releases reservations of orders
// that no longer rest and any excess on orders that do. Any failure halts
// the exchange: the engine has already moved on.
func (x *Exchange) settle(ctx context.Context, good domain.Asset, b *domain.Book, evs []domain.Event) error {
	var touched []uint64
	for _, e := range evs {
		switch e.Kind {
		case domain.EvTrade:
			if err := x.settleTrade(ctx, good, e); err != nil {
				return x.halt(err)
			}
			touched = append(touched, e.OrderID, e.MakerOrderID)
		case domain.EvAccepted, domain.EvCancelled, domain.EvRested:
			touched = append(touched, e.OrderID)
		}
	}
	last := evs[len(evs)-1].Seq
	seen := map[uint64]bool{}
	for _, id := range touched { // event order, so releases are deterministic
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := x.release(ctx, good, b, id, last); err != nil {
			return x.halt(err)
		}
	}
	return nil
}

func (x *Exchange) settleTrade(ctx context.Context, good domain.Asset, e domain.Event) error {
	buyer, seller := e.Player, e.Maker
	buyID, sellID := e.OrderID, e.MakerOrderID
	if e.Side == domain.Sell {
		buyer, seller = seller, buyer
		buyID, sellID = sellID, buyID
	}
	coin := e.Price * e.Qty
	if err := x.consume(good, buyID, coin); err != nil {
		return err
	}
	if err := x.consume(good, sellID, e.Qty); err != nil {
		return err
	}
	var tax int64
	if x.tax != nil {
		tax = domain.TaxOn(coin, x.tax.TaxBps(x.port))
	}
	fill, err := domain.Fill{Port: x.port, Buyer: buyer, Seller: seller, Good: good, Qty: e.Qty, Coin: coin, Tax: tax,
		BuyerFromHold: true, SellerFromHold: true}.Entry(fmt.Sprintf("fill:%s:%d", good, e.Seq))
	if err != nil {
		return err
	}
	return x.post(ctx, fill)
}

func (x *Exchange) consume(good domain.Asset, id uint64, amount int64) error {
	r := x.reserved[orderRef{good, id}]
	if r == nil || r.amount < amount {
		return fmt.Errorf("order %s/%d: reservation short of %d", good, id, amount)
	}
	r.amount -= amount
	return nil
}

// release returns whatever order id holds beyond what its resting remainder
// needs, and forgets reservations of orders that no longer rest.
func (x *Exchange) release(ctx context.Context, good domain.Asset, b *domain.Book, id, seq uint64) error {
	ref := orderRef{good, id}
	r := x.reserved[ref]
	if r == nil {
		return nil
	}
	var need int64
	if o, resting := b.Order(id); resting {
		need = o.Remaining
		if o.Side == domain.Buy {
			need = o.Price * o.Remaining
		}
	} else {
		delete(x.reserved, ref)
	}
	excess := r.amount - need
	if excess < 0 {
		return fmt.Errorf("order %s/%d: reserved %d, needs %d", good, id, r.amount, need)
	}
	if excess == 0 {
		return nil
	}
	r.amount = need
	e, err := domain.Transfer(fmt.Sprintf("release:%s:%d:%d", good, id, seq), domain.EntryRelease,
		domain.HoldAccount(x.port, r.player), domain.PlayerAccount(x.port, r.player), r.asset, excess)
	if err != nil {
		return err
	}
	return x.post(ctx, e)
}

// stillLeased halts the exchange if its lease is gone.
func (x *Exchange) stillLeased(ctx context.Context) error {
	if err := x.lease.Alive(ctx); err != nil {
		return x.halt(fmt.Errorf("%w: %v", ports.ErrLeaseLost, err))
	}
	return nil
}

// record appends to the event log. The engine has already applied the
// command, so a failed append halts the exchange. A record carries no ledger
// receipt: auditors tie a trade to its fill by recomputing the key
// fill:<good>:<seq> under the actor exchange:<port>:<epoch>.
func (x *Exchange) record(ctx context.Context, rec ports.MarketRecord) error {
	rec.Port, rec.Epoch = x.port, x.epoch
	if err := x.log.Append(ctx, rec); err != nil {
		return x.halt(fmt.Errorf("event log: %w", err))
	}
	return nil
}

func (x *Exchange) halt(err error) error {
	x.halted = err
	return fmt.Errorf("%w: %w", ErrHalted, err)
}

// Depth returns up to n levels per side of good's book. Reads do not check
// the lease and may serve a halted or superseded exchange's view; never
// build a write path on them.
func (x *Exchange) Depth(good domain.Asset, n int) (bids, asks []domain.DepthLevel, err error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	b, ok := x.books[good]
	if !ok {
		return nil, nil, fmt.Errorf("%w: %s", ErrUnknownGood, good)
	}
	bids, asks = b.Depth(n)
	return bids, asks, nil
}

// Reserved returns the total each player has reserved per asset across all
// orders. It must always equal the hold balances at the port.
func (x *Exchange) Reserved() map[domain.BalanceKey]int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := map[domain.BalanceKey]int64{}
	for _, r := range x.reserved {
		if r.amount != 0 {
			out[domain.BalanceKey{Account: domain.HoldAccount(x.port, r.player), Asset: r.asset}] += r.amount
		}
	}
	return out
}

// Replay feeds one epoch's records for a good through a fresh book and
// checks that every command reproduces its recorded events exactly. Books
// start empty each epoch, so records from different epochs or ports are
// rejected. It returns the rebuilt book.
func Replay(port string, epoch int64, good domain.Asset, recs []ports.MarketRecord) (*domain.Book, error) {
	b, err := domain.NewBook(port, good)
	if err != nil {
		return nil, err
	}
	for i, r := range recs {
		if r.Port != port || r.Epoch != epoch || r.Good != good {
			return nil, fmt.Errorf("record %d is for %s/%d/%s, not %s/%d/%s", i, r.Port, r.Epoch, r.Good, port, epoch, good)
		}
		var got []domain.Event
		switch {
		case r.Place != nil && r.Cancel == nil:
			got = b.Place(*r.Place)
		case r.Cancel != nil && r.Place == nil:
			got = b.Cancel(*r.Cancel)
		default:
			return nil, fmt.Errorf("record %d: need exactly one command", i)
		}
		if len(got) != len(r.Events) {
			return nil, fmt.Errorf("record %d: replay produced %d events, log has %d", i, len(got), len(r.Events))
		}
		for j := range got {
			if got[j] != r.Events[j] {
				return nil, fmt.Errorf("record %d event %d: replay %v, log %v", i, j, got[j], r.Events[j])
			}
		}
	}
	return b, nil
}

// Book returns good's book for read-only inspection by tests and audits.
func (x *Exchange) Book(good domain.Asset) *domain.Book {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.books[good]
}

// Alive reports whether the exchange can still act: not halted and still
// holding its port lease. It is cheap enough for a health check.
func (x *Exchange) Alive(ctx context.Context) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.halted != nil {
		return fmt.Errorf("%w: %w", ErrHalted, x.halted)
	}
	return x.lease.Alive(ctx)
}

// Remaining returns how much of order id still rests in good's book, or 0
// if it no longer rests.
func (x *Exchange) Remaining(good domain.Asset, id uint64) int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	if b, ok := x.books[good]; ok {
		if o, resting := b.Order(id); resting {
			return o.Remaining
		}
	}
	return 0
}

// SetTaxPolicy makes later fills pay the port's tax, out of the seller's
// proceeds, to the port's tax sink. Call before serving.
func (x *Exchange) SetTaxPolicy(p ports.TaxPolicy) { x.tax = p }
