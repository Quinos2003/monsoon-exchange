package ws

import (
	"errors"

	"github.com/Quinos2003/monsoon-exchange/internal/core/domain"
	"github.com/Quinos2003/monsoon-exchange/internal/core/ports"
	"github.com/Quinos2003/monsoon-exchange/internal/core/service"
)

// Inbound is any client message. Type selects which fields matter. Place
// and cancel without a port go to the home port.
//
//	{"type":"hello","player":"asha"}                      register a new name
//	{"type":"hello","player":"asha","secret":"<base64url>"} log in
//	{"type":"place","reqId":"1","port":"kaveri","good":"RICE","coid":"c1","side":"buy","orderType":"limit","price":120,"qty":5}
//	{"type":"place","reqId":"2","good":"RICE","coid":"c2","side":"buy","orderType":"market","qty":5,"budget":900}
//	{"type":"cancel","reqId":"3","good":"RICE","orderId":7}
type Inbound struct {
	Type      string `json:"type"`
	ReqID     string `json:"reqId,omitempty"`
	Player    string `json:"player,omitempty"`
	Secret    string `json:"secret,omitempty"`
	Port      string `json:"port,omitempty"`
	Good      string `json:"good,omitempty"`
	COID      string `json:"coid,omitempty"`
	Side      string `json:"side,omitempty"`
	OrderType string `json:"orderType,omitempty"`
	Price     int64  `json:"price,omitempty"`
	Qty       int64  `json:"qty,omitempty"`
	Budget    int64  `json:"budget,omitempty"`
	OrderID   uint64 `json:"orderId,omitempty"`
}

// Outbound message types.
const (
	TypeWelcome  = "welcome"
	TypeBalances = "balances"
	TypeBook     = "book"
	TypeAck      = "ack"
	TypeTrade    = "trade"
	TypeFill     = "fill"
	TypeError    = "error"
)

// Welcome answers hello. Secret is set only when the hello registered the
// name: it is shown once and is the only way to log in as that player again.
type Welcome struct {
	Type   string   `json:"type"`
	Player string   `json:"player"`
	Secret string   `json:"secret,omitempty"`
	Port   string   `json:"port"`  // home port
	Ports  []string `json:"ports"` // every port, home first
	Goods  []string `json:"goods"`
}

// Balances is a player's spendable and reserved holdings at one port, in
// minor units.
type Balances struct {
	Type      string           `json:"type"`
	Port      string           `json:"port"`
	Spendable map[string]int64 `json:"spendable"`
	Held      map[string]int64 `json:"held"`
}

// Level is one aggregated price level.
type Level struct {
	Price  int64 `json:"price"`
	Qty    int64 `json:"qty"`
	Orders int   `json:"orders"`
}

// Book is a depth snapshot for one good, best levels first.
type Book struct {
	Type string  `json:"type"`
	Port string  `json:"port"`
	Good string  `json:"good"`
	Bids []Level `json:"bids"`
	Asks []Level `json:"asks"`
}

// Event is an engine event as sent to the player who caused it.
type Event struct {
	Seq      uint64 `json:"seq"`
	Kind     string `json:"kind"`
	OrderID  uint64 `json:"orderId,omitempty"`
	COID     string `json:"coid,omitempty"`
	Side     string `json:"side,omitempty"`
	Price    int64  `json:"price,omitempty"`
	Qty      int64  `json:"qty,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Replayed bool   `json:"replayed,omitempty"`
}

// Ack answers a place or cancel with the caller's events.
type Ack struct {
	Type   string  `json:"type"`
	ReqID  string  `json:"reqId"`
	Events []Event `json:"events"`
}

// Trade is the public print of a fill. Side is the taker's side.
type Trade struct {
	Type  string `json:"type"`
	Port  string `json:"port"`
	Good  string `json:"good"`
	Seq   uint64 `json:"seq"`
	Price int64  `json:"price"`
	Qty   int64  `json:"qty"`
	Side  string `json:"side"`
}

// Fill tells one party of a trade about their own order: its id, side, the
// fill's price and qty, and how much of the order is still unfilled.
type Fill struct {
	Type      string `json:"type"`
	Port      string `json:"port"`
	Good      string `json:"good"`
	Seq       uint64 `json:"seq"`
	OrderID   uint64 `json:"orderId"`
	Side      string `json:"side"`
	Price     int64  `json:"price"`
	Qty       int64  `json:"qty"`
	Remaining int64  `json:"remaining"`
}

// Error reports a failed request. Code is stable; Message is for humans.
type Error struct {
	Type    string `json:"type"`
	ReqID   string `json:"reqId,omitempty"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Error codes. Each has one fixed client-facing message; details go to the
// server log only.
const (
	CodeBadRequest         = "bad-request"
	CodeNeedHello          = "hello-first"
	CodeFunds              = "insufficient-funds"
	CodeConflict           = "idempotency-conflict"
	CodeUnknownGood        = "unknown-good"
	CodeUnknownPort        = "unknown-port"
	CodeHalted             = "halted"
	CodeInvalidPlayer      = "invalid-player"
	CodeNameTaken          = "name-taken"
	CodeBadCredentials     = "bad-credentials"
	CodeRegistrationClosed = "registration-closed"
	CodeRateLimited        = "rate-limited"
	CodeInternal           = "internal"
)

var codeMessages = map[string]string{
	CodeBadRequest:         "malformed or unknown request",
	CodeNeedHello:          "send hello first",
	CodeFunds:              "not enough funds",
	CodeConflict:           "client order id already used for a different order",
	CodeUnknownGood:        "no market for that good",
	CodeUnknownPort:        "no such port",
	CodeHalted:             "market halted",
	CodeInvalidPlayer:      "names are 1-64 of a-z, 0-9, - or _",
	CodeNameTaken:          "that name is taken; log in with its secret",
	CodeBadCredentials:     "unknown name or wrong secret",
	CodeRegistrationClosed: "registration is closed",
	CodeRateLimited:        "too many requests; slow down",
	CodeInternal:           "internal error",
}

func errorCode(err error) string {
	switch {
	case errors.Is(err, domain.ErrInsufficientFunds):
		return CodeFunds
	case errors.Is(err, domain.ErrIdempotencyConflict):
		return CodeConflict
	case errors.Is(err, service.ErrUnknownGood):
		return CodeUnknownGood
	case errors.Is(err, service.ErrHalted):
		return CodeHalted
	case errors.Is(err, domain.ErrInvalidAccount), errors.Is(err, service.ErrWeakSecret):
		return CodeInvalidPlayer
	case errors.Is(err, ports.ErrPlayerExists):
		return CodeNameTaken
	case errors.Is(err, ports.ErrPlayerLimit):
		return CodeRegistrationClosed
	case errors.Is(err, service.ErrBadCredentials):
		return CodeBadCredentials
	}
	return CodeInternal
}

var kindNames = map[domain.EventKind]string{
	domain.EvAccepted: "accepted", domain.EvRejected: "rejected", domain.EvTrade: "trade",
	domain.EvRested: "rested", domain.EvCancelled: "cancelled",
}

func sideName(s domain.Side) string {
	switch s {
	case domain.Buy:
		return "buy"
	case domain.Sell:
		return "sell"
	}
	return ""
}

func parseSide(s string) domain.Side {
	switch s {
	case "buy":
		return domain.Buy
	case "sell":
		return domain.Sell
	}
	return 0
}

func parseType(s string) domain.OrderType {
	switch s {
	case "limit":
		return domain.Limit
	case "market":
		return domain.Market
	}
	return 0
}

func toEvent(e domain.Event) Event {
	return Event{Seq: e.Seq, Kind: kindNames[e.Kind], OrderID: e.OrderID, COID: e.ClientOrderID,
		Side: sideName(e.Side), Price: e.Price, Qty: e.Qty, Reason: e.Reason, Replayed: e.Replayed}
}

func toLevels(ls []domain.DepthLevel) []Level {
	out := make([]Level, len(ls))
	for i, l := range ls {
		out[i] = Level{Price: l.Price, Qty: l.Qty, Orders: l.Orders}
	}
	return out
}
