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
//	{"type":"dispatch","reqId":"4","from":"kaveri","to":"saltmere","cargo":{"RICE":20}}
//	{"type":"watch","x":30000,"y":90000}
//	{"type":"raise","reqId":"5","port":"kaveri"}
//	{"type":"steer","reqId":"6","x":60000,"y":100000}
//	{"type":"attack","reqId":"7","caravan":"c12"}
//	{"type":"dock","reqId":"8"}
//	{"type":"guild-create","reqId":"9","guild":"tidecallers"}
//	{"type":"guild-join","reqId":"10","guild":"tidecallers"}
//	{"type":"guild-leave","reqId":"11"}
//	{"type":"claim","reqId":"12","port":"kaveri","stake":50000}
//	{"type":"tax","reqId":"13","port":"kaveri","bps":300}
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
	// dispatch
	From    string           `json:"from,omitempty"`
	To      string           `json:"to,omitempty"`
	Cargo   map[string]int64 `json:"cargo,omitempty"`
	Escorts int64            `json:"escorts,omitempty"`
	// watch and steer: a map point
	X int64 `json:"x,omitempty"`
	Y int64 `json:"y,omitempty"`
	// attack
	Caravan string `json:"caravan,omitempty"`
	// guilds
	Guild string `json:"guild,omitempty"`
	Stake int64  `json:"stake,omitempty"`
	Bps   int64  `json:"bps,omitempty"`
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
	CodeNoRoute            = "no-route"
	CodeBadCargo           = "bad-cargo"
	CodeNoBand             = "no-band"
	CodeBandExists         = "band-exists"
	CodeNotReady           = "not-ready"
	CodeOutOfRange         = "out-of-range"
	CodeUnknownCaravan     = "unknown-caravan"
	CodeOwnCaravan         = "own-caravan"
	CodeNotAtPort          = "not-at-port"
	CodeAlreadyRaided      = "already-raided"
	CodeRouteClosed        = "route-closed"
	CodeBadGuild           = "bad-guild"
	CodeGuildTaken         = "guild-taken"
	CodeNoGuild            = "no-guild"
	CodeInGuild            = "in-guild"
	CodeGuildFull          = "guild-full"
	CodeStakeTooLow        = "stake-too-low"
	CodeAlreadyHeld        = "already-held"
	CodeNotHolder          = "not-holder"
	CodeBadTax             = "bad-tax"
	CodeContested          = "contested"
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
	CodeNoRoute:            "no route between those ports",
	CodeBadCargo:           "cargo must be known goods in positive whole units, escorts 0-5",
	CodeNoBand:             "raise a band first",
	CodeBandExists:         "you already have a band",
	CodeNotReady:           "your band is regrouping",
	CodeOutOfRange:         "that caravan is out of reach",
	CodeUnknownCaravan:     "no such caravan on the road",
	CodeOwnCaravan:         "that is your own caravan",
	CodeNotAtPort:          "dock at a port",
	CodeAlreadyRaided:      "that caravan was already raided this trip",
	CodeRouteClosed:        "the monsoon has closed that sea lane",
	CodeBadGuild:           "guild names are 1-64 of a-z, 0-9, - or _",
	CodeGuildTaken:         "that guild name is taken",
	CodeNoGuild:            "join a guild first, or no such guild",
	CodeInGuild:            "you are already in a guild",
	CodeGuildFull:          "that guild is full",
	CodeStakeTooLow:        "stake more to claim that port",
	CodeAlreadyHeld:        "your guild already holds that port",
	CodeNotHolder:          "your guild does not hold that port",
	CodeBadTax:             "tax is 0 to 500 basis points",
	CodeContested:          "someone else claimed it first; try again",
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
	case errors.Is(err, service.ErrUnknownPort):
		return CodeUnknownPort
	case errors.Is(err, domain.ErrNoRoute):
		return CodeNoRoute
	case errors.Is(err, domain.ErrInvalidTrip):
		return CodeBadCargo
	case errors.Is(err, domain.ErrInvalidBand):
		return CodeBadRequest
	case errors.Is(err, service.ErrNoBand):
		return CodeNoBand
	case errors.Is(err, service.ErrBandExists):
		return CodeBandExists
	case errors.Is(err, service.ErrNotReady):
		return CodeNotReady
	case errors.Is(err, service.ErrOutOfRange):
		return CodeOutOfRange
	case errors.Is(err, service.ErrUnknownCaravan):
		return CodeUnknownCaravan
	case errors.Is(err, service.ErrOwnCaravan):
		return CodeOwnCaravan
	case errors.Is(err, service.ErrAlreadyRaided):
		return CodeAlreadyRaided
	case errors.Is(err, service.ErrNotAtPort):
		return CodeNotAtPort
	case errors.Is(err, service.ErrRouteClosed):
		return CodeRouteClosed
	case errors.Is(err, domain.ErrInvalidGuild):
		return CodeBadGuild
	case errors.Is(err, ports.ErrGuildExists):
		return CodeGuildTaken
	case errors.Is(err, ports.ErrUnknownGuild), errors.Is(err, ports.ErrNotInGuild):
		return CodeNoGuild
	case errors.Is(err, ports.ErrInGuild):
		return CodeInGuild
	case errors.Is(err, ports.ErrGuildFull):
		return CodeGuildFull
	case errors.Is(err, service.ErrStakeTooLow):
		return CodeStakeTooLow
	case errors.Is(err, service.ErrAlreadyHeld):
		return CodeAlreadyHeld
	case errors.Is(err, service.ErrNotHolder):
		return CodeNotHolder
	case errors.Is(err, domain.ErrInvalidTax):
		return CodeBadTax
	case errors.Is(err, ports.ErrControlMoved):
		return CodeContested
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

// World message types.
const (
	TypeWorld      = "world"
	TypeCaravans   = "caravans"
	TypeDispatched = "dispatched"
	TypeArrival    = "arrival"
)

// WorldPoint is a map position in metres.
type WorldPoint struct {
	X int64 `json:"x"`
	Y int64 `json:"y"`
}

// WorldPort is a port on the map.
type WorldPort struct {
	Name string     `json:"name"`
	Pos  WorldPoint `json:"pos"`
}

// WorldRoute is a road or sea lane between two ports.
type WorldRoute struct {
	From string       `json:"from"`
	To   string       `json:"to"`
	Sea  bool         `json:"sea"`
	Path []WorldPoint `json:"path"`
}

// World is the static map, sent once after welcome.
type World struct {
	Type           string       `json:"type"`
	Width          int64        `json:"width"`
	Height         int64        `json:"height"`
	ZoneSize       int64        `json:"zoneSize"`
	TicksPerSecond int          `json:"ticksPerSecond"`
	Ports          []WorldPort  `json:"ports"`
	Routes         []WorldRoute `json:"routes"`
}

// Caravan is one caravan as seen on the map.
type Caravan struct {
	Caravan   string     `json:"caravan"`
	Owner     string     `json:"owner"`
	From      string     `json:"from"`
	To        string     `json:"to"`
	Pos       WorldPoint `json:"pos"`
	Travelled int64      `json:"travelled"`
	Length    int64      `json:"length"`
}

// Caravans lists every caravan in the zones a client watches. Zones it
// watches that are not listed are empty.
type Caravans struct {
	Type     string    `json:"type"`
	Tick     int64     `json:"tick"`
	Zones    []string  `json:"zones"`
	Caravans []Caravan `json:"caravans"`
	Bands    []BandMsg `json:"bands"`
}

// Dispatched answers a dispatch: the caravan is loaded and on its way.
type Dispatched struct {
	Type    string `json:"type"`
	ReqID   string `json:"reqId"`
	Caravan string `json:"caravan"`
	From    string `json:"from"`
	To      string `json:"to"`
	Depart  int64  `json:"depart"`
	Arrive  int64  `json:"arrive"`
	// Pending: the load has not settled yet and is retried by the server;
	// the caravan may still depart, or be cancelled if the goods are not
	// there. Do not dispatch again.
	Pending bool `json:"pending,omitempty"`
}

// Arrival tells a caravan's owner its cargo is unloaded at To.
type Arrival struct {
	Type    string           `json:"type"`
	Caravan string           `json:"caravan"`
	To      string           `json:"to"`
	Cargo   map[string]int64 `json:"cargo"`
}

// Raid message types.
const (
	TypeBand   = "band"
	TypeRaid   = "raid"
	TypeRaided = "raided"
	TypeDocked = "docked"
)

// BandMsg is a raider band on the map, or the client's own band after a
// raise or steer.
type BandMsg struct {
	Type    string     `json:"type,omitempty"`
	Owner   string     `json:"owner"`
	Pos     WorldPoint `json:"pos"`
	Target  WorldPoint `json:"target"`
	ReadyAt int64      `json:"readyAt,omitempty"`
}

// Raid answers an attack.
type Raid struct {
	Type    string           `json:"type"`
	ReqID   string           `json:"reqId"`
	Caravan string           `json:"caravan"`
	Hit     bool             `json:"hit"`
	Loot    map[string]int64 `json:"loot"`
	ReadyAt int64            `json:"readyAt"`
}

// Raided tells a caravan's owner it lost cargo.
type Raided struct {
	Type    string           `json:"type"`
	Caravan string           `json:"caravan"`
	By      string           `json:"by"`
	Loot    map[string]int64 `json:"loot"`
}

// Docked answers a dock: the band's cargo is now in the player's account
// at Port.
type Docked struct {
	Type  string           `json:"type"`
	ReqID string           `json:"reqId"`
	Port  string           `json:"port"`
	Cargo map[string]int64 `json:"cargo"`
}

// Guild and realm message types.
const (
	TypeGuild = "guild"
	TypeRealm = "realm"
)

// GuildMsg tells a player their guild and its members ("" if none).
type GuildMsg struct {
	Type    string   `json:"type"`
	ReqID   string   `json:"reqId,omitempty"`
	Guild   string   `json:"guild"`
	Members []string `json:"members"`
}

// PortControl is one held port.
type PortControl struct {
	Port   string `json:"port"`
	Guild  string `json:"guild"`
	Stake  int64  `json:"stake"`
	TaxBps int64  `json:"taxBps"`
}

// Realm is the state of the coast: the season and who holds which port.
// It is sent after welcome and to everyone whenever it changes.
type Realm struct {
	Type       string        `json:"type"`
	Season     string        `json:"season"`
	SeasonEnds int64         `json:"seasonEnds"` // tick
	SeaOpen    bool          `json:"seaOpen"`
	Controls   []PortControl `json:"controls"`
}
