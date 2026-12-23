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
	// engine and ledger may disagree. The exchange refuses further commands
	// until an operator reconciles and restarts it.
	ErrHalted = errors.New("exchange halted")
)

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
type Exchange struct {
	port   string
	actor  string
	ledger ports.Ledger
	log    ports.EventLog

	mu       sync.Mutex
	books    map[domain.Asset]*domain.Book
	reserved map[orderRef]*reservation
	halted   error
}

type orderRef struct {
	good domain.Asset
	id   uint64
}

// NewExchange opens a book for each good at port. Every command a book
// processes is appended to log before it is settled.
func NewExchange(port string, ledger ports.Ledger, log ports.EventLog, goods []domain.Asset) (*Exchange, error) {
	x := &Exchange{
		port:     port,
		actor:    "exchange:" + port,
		ledger:   ledger,
		log:      log,
		books:    map[domain.Asset]*domain.Book{},
		reserved: map[orderRef]*reservation{},
	}
	for _, g := range goods {
		b, err := domain.NewBook(port, g)
		if err != nil {
			return nil, err
		}
		x.books[g] = b
	}
	return x, nil
}

// Port returns the port this exchange serves.
func (x *Exchange) Port() string { return x.port }

func (x *Exchange) book(good domain.Asset) (*domain.Book, error) {
	if x.halted != nil {
		return nil, fmt.Errorf("%w: %v", ErrHalted, x.halted)
	}
	b, ok := x.books[good]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnknownGood, good)
	}
	return b, nil
}

// Place reserves funds for cmd, runs it through good's book and settles the
// resulting trades. A repeated ClientOrderID replays both the reservation
// and the engine acknowledgement, so nothing moves twice; Replayed events
// are acknowledgements for the caller and must not be published. If the
// reservation fails (for example ErrInsufficientFunds, or
// ErrIdempotencyConflict for a reused id with a different cost) the engine
// never sees the command. Only qty*price actually traded moves to sellers;
// the rest of a reservation is released.
func (x *Exchange) Place(ctx context.Context, good domain.Asset, cmd domain.PlaceOrder) ([]domain.Event, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	b, err := x.book(good)
	if err != nil {
		return nil, err
	}
	if err := cmd.Validate(); err != nil {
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
	key := fmt.Sprintf("reserve:%s:%s:%s", good, cmd.Player, cmd.ClientOrderID)
	hold, err := domain.Transfer(key, domain.EntryHold, domain.PlayerAccount(x.port, cmd.Player),
		domain.HoldAccount(x.port, cmd.Player), asset, amount)
	if err != nil {
		return nil, err
	}
	if _, err := x.ledger.Post(ctx, x.actor, hold); err != nil {
		return nil, err
	}
	evs := b.Place(cmd)
	if len(evs) == 1 && (evs[0].Replayed || evs[0].Reason == domain.RejectReuse) {
		// Replay, or a reused id whose different command happened to cost
		// the same: the reservation replayed too, so nothing to settle.
		return evs, nil
	}
	if err := x.record(ctx, ports.MarketRecord{Good: good, Place: &cmd, Events: evs}); err != nil {
		return evs, err
	}
	if evs[0].Kind == domain.EvAccepted {
		x.reserved[orderRef{good, evs[0].OrderID}] = &reservation{player: cmd.Player, asset: asset, amount: amount}
	}
	return evs, x.settle(ctx, good, b, evs)
}

// Cancel cancels a resting order and releases its reservation.
func (x *Exchange) Cancel(ctx context.Context, good domain.Asset, cmd domain.CancelOrder) ([]domain.Event, error) {
	x.mu.Lock()
	defer x.mu.Unlock()
	b, err := x.book(good)
	if err != nil {
		return nil, err
	}
	evs := b.Cancel(cmd)
	if err := x.record(ctx, ports.MarketRecord{Good: good, Cancel: &cmd, Events: evs}); err != nil {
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
	fill, err := domain.Fill{Port: x.port, Buyer: buyer, Seller: seller, Good: good, Qty: e.Qty, Coin: coin,
		BuyerFromHold: true, SellerFromHold: true}.Entry(fmt.Sprintf("fill:%s:%d", good, e.Seq))
	if err != nil {
		return err
	}
	_, err = x.ledger.Post(ctx, x.actor, fill)
	return err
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
// needs.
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
	_, err = x.ledger.Post(ctx, x.actor, e)
	return err
}

// record appends to the event log. The engine has already applied the
// command, so a failed append halts the exchange.
func (x *Exchange) record(ctx context.Context, rec ports.MarketRecord) error {
	if err := x.log.Append(ctx, rec); err != nil {
		return x.halt(fmt.Errorf("event log: %w", err))
	}
	return nil
}

func (x *Exchange) halt(err error) error {
	x.halted = err
	return fmt.Errorf("%w: %v", ErrHalted, err)
}

// Depth returns up to n levels per side of good's book.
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
// orders. Test and reconciliation helper: it must equal the hold balances.
func (x *Exchange) Reserved() map[domain.BalanceKey]int64 {
	x.mu.Lock()
	defer x.mu.Unlock()
	out := map[domain.BalanceKey]int64{}
	for _, r := range x.reserved {
		out[domain.BalanceKey{Account: domain.HoldAccount(x.port, r.player), Asset: r.asset}] += r.amount
	}
	return out
}

// Replay feeds a good's records through a fresh book and checks that every
// command reproduces its recorded events exactly. It returns the rebuilt
// book.
func Replay(port string, good domain.Asset, recs []ports.MarketRecord) (*domain.Book, error) {
	b, err := domain.NewBook(port, good)
	if err != nil {
		return nil, err
	}
	for i, r := range recs {
		if r.Good != good {
			return nil, fmt.Errorf("record %d is for %s, not %s", i, r.Good, good)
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

// ReleaseOrphanHolds returns funds held for orders this exchange does not
// know about to their owners. Books are not yet recovered from the event
// log, so after a restart every hold at the port is orphaned. bootID makes
// the release keys unique per start. Call before serving.
func (x *Exchange) ReleaseOrphanHolds(ctx context.Context, holds map[domain.BalanceKey]int64, bootID string) error {
	x.mu.Lock()
	defer x.mu.Unlock()
	if len(x.reserved) > 0 {
		return fmt.Errorf("exchange %s already has open orders", x.port)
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
		if k.Account.Kind() != domain.KindHold || k.Account.Port() != x.port || holds[k] <= 0 {
			continue
		}
		e, err := domain.Transfer(fmt.Sprintf("orphan:%s:%s:%s", bootID, k.Account.Owner(), k.Asset), domain.EntryRelease,
			k.Account, domain.PlayerAccount(x.port, k.Account.Owner()), k.Asset, holds[k])
		if err != nil {
			return err
		}
		if _, err := x.ledger.Post(ctx, x.actor, e); err != nil {
			return err
		}
	}
	return nil
}
