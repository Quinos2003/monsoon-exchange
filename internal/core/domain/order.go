package domain

import (
	"errors"
	"fmt"
)

// ErrInvalidOrder marks commands the engine rejects up front.
var ErrInvalidOrder = errors.New("invalid order")

// Side of an order.
type Side uint8

const (
	Buy  Side = 1
	Sell Side = 2
)

func (s Side) String() string {
	switch s {
	case Buy:
		return "buy"
	case Sell:
		return "sell"
	}
	return fmt.Sprintf("side(%d)", uint8(s))
}

// OrderType of an order.
type OrderType uint8

const (
	// Limit orders trade at their price or better and rest if unfilled.
	Limit OrderType = 1
	// Market orders trade immediately against the book; any remainder is
	// cancelled. A market buy spends at most Budget coin.
	Market OrderType = 2
)

// Engine limits. MaxPrice*MaxQty fits comfortably in int64.
const (
	MaxPrice = 1_000_000_000 // cowries per unit
	MaxQty   = 1_000_000     // units per order
)

// PlaceOrder asks the engine to add an order for Player. ClientOrderID is
// the player's idempotency key for the order.
type PlaceOrder struct {
	Player        string
	ClientOrderID string
	Side          Side
	Type          OrderType
	Price         int64 // limit only
	Qty           int64
	Budget        int64 // market buy only: most coin to spend
}

// Validate checks the command's fields.
func (p PlaceOrder) Validate() error {
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrInvalidOrder, why) }
	switch {
	case !ValidName(p.Player):
		return bad("invalid player")
	case p.ClientOrderID == "" || len(p.ClientOrderID) > 64:
		return bad("client order id must be 1-64 bytes")
	case p.Side != Buy && p.Side != Sell:
		return bad("unknown side")
	case p.Qty <= 0 || p.Qty > MaxQty:
		return bad("qty out of range")
	}
	switch p.Type {
	case Limit:
		if p.Price <= 0 || p.Price > MaxPrice {
			return bad("price out of range")
		}
		if p.Budget != 0 {
			return bad("budget is for market buys only")
		}
	case Market:
		if p.Price != 0 {
			return bad("market orders carry no price")
		}
		if p.Side == Buy && (p.Budget <= 0 || p.Budget > MaxPrice*MaxQty) {
			return bad("market buy needs a budget in range")
		}
		if p.Side == Sell && p.Budget != 0 {
			return bad("budget is for market buys only")
		}
	default:
		return bad("unknown order type")
	}
	return nil
}

// CancelOrder asks the engine to cancel Player's resting order OrderID.
type CancelOrder struct {
	Player  string
	OrderID uint64
}

// EventKind classifies engine events.
type EventKind uint8

const (
	EvAccepted  EventKind = 1 // order taken; OrderID assigned
	EvRejected  EventKind = 2 // command refused; Reason says why
	EvTrade     EventKind = 3 // a fill between a resting maker and the taker
	EvRested    EventKind = 4 // order now rests with Qty remaining
	EvCancelled EventKind = 5 // Qty removed from the book or the taker
)

// Cancel reasons.
const (
	ReasonUser      = "user"
	ReasonSelfTrade = "self-trade" // resting order met its owner's taker
	ReasonUnfilled  = "unfilled"   // market remainder
	ReasonBudget    = "budget"     // market buy ran out of budget
	ReasonNotFound  = "not-found"  // cancel of unknown or foreign order
	ReasonDuplicate = "duplicate"  // reserved for adapters
)

// Event is one engine output. Fields not relevant to Kind are zero.
type Event struct {
	Seq           uint64
	Kind          EventKind
	OrderID       uint64
	Player        string
	ClientOrderID string
	Side          Side
	Type          OrderType
	Price         int64
	Qty           int64
	Reason        string
	// Replayed marks an Accepted event returned again for a repeated
	// ClientOrderID; nothing else happened.
	Replayed bool
	// Trade fields. Price is the maker's price, Qty the filled quantity,
	// Side the taker's side, OrderID the taker's order.
	MakerOrderID uint64
	Maker        string
}

func (e Event) String() string {
	switch e.Kind {
	case EvTrade:
		return fmt.Sprintf("%d trade taker=%d/%s maker=%d/%s %s %d@%d",
			e.Seq, e.OrderID, e.Player, e.MakerOrderID, e.Maker, e.Side, e.Qty, e.Price)
	case EvRejected:
		return fmt.Sprintf("%d rejected %s/%s: %s", e.Seq, e.Player, e.ClientOrderID, e.Reason)
	}
	name := "cancelled"
	switch e.Kind {
	case EvAccepted:
		name = "accepted"
	case EvRested:
		name = "rested"
	}
	return fmt.Sprintf("%d %s order=%d/%s coid=%s %s type=%d %d@%d reason=%s replayed=%v",
		e.Seq, name, e.OrderID, e.Player, e.ClientOrderID, e.Side, e.Type, e.Qty, e.Price, e.Reason, e.Replayed)
}
