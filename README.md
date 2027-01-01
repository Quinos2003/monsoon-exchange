# Monsoon Exchange

A persistent online trading world set on a fictional monsoon coast. Players run caravans and ships between port cities, trade goods on each port's live order-book exchange, and form guilds that fight for control of the ports. Caravans move in real time and can be raided on the way. Monsoon seasons shift sea routes, travel times and prices.

This README is the spec. Code follows it; when they disagree, fix one of them in the same PR.

## The world

The coast has a handful of ports. Each one produces some goods cheaply and wants others badly.

| Port | Character | Cheap here | Wanted here |
|---|---|---|---|
| Kaveri Reach | river delta, rice terraces | rice, jute | iron, salt |
| Saltmere | tidal salt flats | salt, dried fish | timber, cloth |
| Ambergate | hill-forest timber town | timber, pepper | rice, salt |
| Tamraghat | copper and iron foundries | iron, copper | pepper, cloth |
| Indrasar | weaving capital, guild seat | cloth, indigo | jute, copper |

Goods are fungible units (`RICE`, `SALT`, `IRON`, ...). Coins (`COIN`) are the currency. All quantities and prices are integers: coins are stored in minor units (1 coin = 100 paise-like "cowries"), goods in whole units.

## Gameplay

- **Trade.** Every port runs its own exchange: one order book per good, quoted in coins. Players post limit orders or take liquidity with market orders. Trades settle instantly against the player's account at that port.
- **Haul.** Goods and coins sit at a port. To sell rice in Ambergate you must carry it there: load a caravan (land) or ship (sea), pick a route and depart. The caravan moves across the map in real time.
- **Raid.** Caravans on the road are visible to nearby players. A raider who catches a caravan can attack; the server decides hits and outcomes. Lost cargo moves to the raider through the ledger, like any other transfer. Escorts (hired or guild members) travel alongside to defend.
  - A caravan can be looted once per trip, by anyone; a repelled attack does not count. Raising a band is free for now (one per player); a fee is tracked in issue #20.
  - Each player may raise one band at a port and steer it across the map; it moves 18 m per tick, faster than any caravan, and its position is server state.
  - An attack needs the band within 600 m of the caravan at the current tick and off cooldown. The roll is an HMAC of band, caravan and tick keyed by a secret seed generated at server start (never sent or logged), so players cannot predict it, and hits with chance strength / (strength + defence): band strength 3, caravan defence 1 + 2 per escort (up to 5, 25 coins each, paid in the same entry as the load).
  - A hit moves a quarter of each carried good (at least one unit) from the caravan's cargo to the band's cargo in one `loot` entry and starts a 1 s cooldown; a miss stuns the band for 5 s. A band unloads its cargo by docking within 1 km of a port. Caravans unload whatever is left on arrival.
- **Guilds.** Players form guilds with a shared treasury. Guilds contest ports; the controlling guild sets a trade tax (capped) on that port's exchange and collects it.
  - A member claims a free port for their guild by staking at least 500 coins from their account there; taking a held port needs 1.5x the holder's stake. Stakes are spent into a system sink, never refunded. The stake's ledger key names the port, the stake it displaces, the guild, the player and the amount: an identical retry replays and never pays twice, while a retry by a teammate or with another amount is a new stake.
  - The holder sets a tax of 0 to 5% (500 bps). Every fill at the port pays it out of the seller's proceeds into the port's tax sink, in the same trade entry. When a season begins, each port's collected tax is paid to its holder's treasury, once per season (keyed by season).
- **Seasons.** The monsoon cycles through dry, pre-monsoon, monsoon and retreat. Sea lanes close or open, land routes flood, and production shifts, which moves prices.
  - Seasons are a pure function of the world tick (30 minutes each, a two-hour cycle), so no scheduler state can drift. In the monsoon sea lanes take no departures and roads run at half speed (75% in the retreat); the season at departure fixes a trip. Market makers quote around a per-season price shift.

## Architecture

Go services in a hexagonal layout, a TypeScript + PixiJS browser client, Postgres for durable state.

```
            browser (TS + PixiJS)
                    |  WebSocket, JSON
                 gateway ----------------+
                 /     \                 |
          exchange      world (zones)    |
       (1 engine/port)  20 Hz tick       |
                 \     /                 |
                  ledger  <--------------+
                    |
                Postgres         orchestration (Temporal, later)
```

| Component | Role |
|---|---|
| gateway | WebSocket endpoint for the client. Authenticates the session, routes commands to exchange/ledger/world, fans out market data and world updates. |
| exchange | One matching engine per port. Single-threaded, deterministic, price-time priority. One process serves a port at a time: opening it takes a new epoch and an exclusive lease, and every ledger key the exchange writes is scoped by that epoch. Orders are round-scoped: they do not survive a restart, and opening a port first returns every hold there to its owner. |
| ledger | Double-entry accounts for coins and every good, per player per port. Every trade, haul, raid and tax is one balanced journal entry. Every transfer carries an idempotency key. A reconciliation check proves the books balance. |
| world | Zone servers running a 20 Hz authoritative tick. Interest management (players only receive entities near them). Caravans hand off between zones as they cross boundaries. Ticks count from a fixed genesis instant and a caravan's position is a pure function of its trip and the tick, so any zone server and any restart compute the same positions. Cargo rides in a `cargo:<player>:<caravan>` ledger account: a `load` entry when it departs, an `unload` entry at the destination, each keyed by caravan. An `arrival` message goes only to owners online at the time and is not replayed; a reconnecting player gets every port's balances on hello, so balances converge. Failing loads and unloads are retried with backoff (1, 2, 4 ticks, up to 5 s). Until per-player caravan and per-frame caps exist, a player's caravan count is bounded only by their stock, so keep `MONSOON_FAUCET` off on any public deployment. Known limit: if a refused load cannot be marked cancelled and the server restarts before it is, the restart retries the load, which starts the trip if the owner now holds the goods; the ledger stays consistent. |
| orchestration | Long-running flows: voyages, guild wars, season changes. Today these need no workflow engine: trips and seasons are pure functions of the tick, and every multi-step flow (claim, load, payout) is a chain of idempotent ledger entries that is safe to retry from the start. Temporal was skipped: it would add a server and a database we can't run on the target budget, for no flow that needs it yet. |
| storage | Postgres for ledger journal, balances and engine snapshots. Redis later for presence and pub/sub. |
| client | TypeScript + PixiJS. Original art, simple shapes are fine. |

### Code layout

```
cmd/                      composition roots (wire adapters into services)
internal/core/domain      entities and rules, no I/O
internal/core/ports       interfaces the core needs or offers
internal/core/service     use cases built on domain + ports
internal/adapters/inbound   WebSocket gateway, bots, world ticker
internal/adapters/outbound  Postgres, in-memory stores, event log
client/                   TypeScript + PixiJS client
```

The core imports only the standard library and itself. An architecture test enforces this.

## Invariants

These hold at all times. Tests assert them; reconciliation checks them in production.

1. **The ledger balances.** For every asset, the sum of all postings in every journal entry is zero, so the sum of all account balances per asset is zero.
2. **No negative balances** on player accounts. A transfer that would overdraw any player account is rejected whole. Only system accounts (mint, market maker seed, sinks) may go negative, and they are flagged as such.
3. **Entries are atomic.** A journal entry applies all of its postings or none.
4. **Idempotent transfers.** Posting a journal entry twice with the same idempotency key has the same effect as posting it once and returns the original result. Reusing a key with a different payload is an error.
5. **Idempotent orders.** Orders carry a client order id; resubmitting the same id returns the original acknowledgement and does not create a second order.
6. **Deterministic matching.** Given the same sequence of commands, an engine produces the same sequence of events, byte for byte. No wall-clock reads, map iteration order or randomness inside the engine.
7. **Price-time priority.** Better price fills first; at the same price, the earlier order fills first.
8. **Reserved funds.** A resting buy order reserves its coins and a resting sell order reserves its goods in a hold account. Cancels and fills release holds through the ledger, so open orders can never be over-committed.
9. **Integer money.** No floats for prices, quantities or balances anywhere in the system.
10. **Conservation of goods.** Goods are only created by production (mint) and destroyed by consumption (sink). Hauling and raiding move them.

## Phases

| Phase | Scope |
|---|---|
| P1 | One port. Exchange + ledger + inventory. Liquidity bots. WebSocket gateway. Minimal client: order book, place order, balances. Postgres persistence. |
| P2 | Multiple ports. Real-time caravans across zones with handoff. World map in the client. |
| P3 | Raids with authoritative movement and hit detection. Escorts. |
| P4 | Guilds, port control and taxes, monsoon seasons (Temporal). Public deploy. |

## Hosting (P4 target)

| Piece | Where | Approx. cost / month |
|---|---|---|
| Game servers (gateway, exchange, world) | Fly.io, Mumbai (`bom`) | ₹800 to ₹1,300 |
| Postgres | Neon | ₹0 to ₹400 |
| Client | Cloudflare Pages | ₹0 |
| Domain | any registrar | ₹70 to ₹100 |
| **Total** | | **₹1,200 to ₹1,800** |

## Deploy

Configs only; nothing here creates accounts or deploys. One game-server machine runs everything (gateway, five exchanges, world, bots); each port's exchange holds an exclusive lease, so do not scale it out.

**Game server (Fly.io, `bom`).** `Dockerfile` builds a static binary into a distroless non-root image; `fly.toml` runs one always-on `shared-cpu-1x` machine with a `/healthz` check.

```
fly launch --no-deploy --copy-config      # once; keeps fly.toml
fly secrets set DATABASE_URL='<Neon direct connection string>'
fly deploy
```

**Postgres (Neon).** Create a project in an Indian or nearby region and use the **direct** connection string, not the pooled one: exchange leases are session advisory locks, which a transaction-mode pooler (PgBouncer) breaks. Migrations run at startup.

**Client (Cloudflare Pages).** Connect the repo with build command `cd client && npm ci && npm run build`, output directory `client/dist`, and build variable `VITE_WS_URL=wss://<fly-app>.fly.dev/ws`. Then set `MONSOON_ORIGINS` in `fly.toml` to the Pages host (and any custom domain).

**Environment.**

| Variable | Where | Set to |
|---|---|---|
| `DATABASE_URL` | Fly secret | Neon direct connection string. Never commit it; locally it lives in the gitignored `.env`. |
| `MONSOON_ADDR` | fly.toml | `0.0.0.0:8080` (Fly's proxy terminates TLS) |
| `MONSOON_ORIGINS` | fly.toml | Pages host(s), e.g. `monsoon-exchange.pages.dev`; never `*` |
| `MONSOON_FAUCET` | fly.toml | `0` (off). `1` gives each new player a starting purse; keep it off in public until the caravan and frame caps in #20 exist. With it off a new player starts with nothing, so a public launch needs another way to fund players first (tracked in #20) |
| `MONSOON_CLIENT_IP_HEADER` | fly.toml | `Fly-Client-IP`, so hello limits are per player rather than shared through Fly's proxy. Safe only because the machine is reachable solely through Fly's proxy, which overwrites the header; leave unset when no such proxy sets it |
| `MONSOON_MAX_PLAYERS` | fly.toml | registration cap |
| `MONSOON_BOTS` | fly.toml | `off` to stop the liquidity bots |
| `VITE_WS_URL` | Pages build | the server's `wss://` URL |

## Local development

```
go test -race ./...          # unit + property tests
MONSOON_FAUCET=1 go run ./cmd/monsoon   # in-memory server on 127.0.0.1:8080
cd client && npm install && npm run dev
```

Client notes:

- `npm test` runs the coin parsing tests (Node's built-in runner); `npm run build` type-checks and bundles.
- `?player=name` logs straight in, in dev builds only.
- Built for a separate origin (Cloudflare Pages): set `VITE_WS_URL` (e.g. `wss://api.example.com/ws`) at build time and add the page's host to the server's `MONSOON_ORIGINS`. Without `VITE_WS_URL` the client uses `/ws` on its own host, which only works behind the Vite dev or preview proxy.
- The player's secret is kept in `localStorage` in clear text, so any script running on the page can read it. The page loads no third-party scripts.
- Known limits: open orders and the trade tape live only in the tab. After a reload the client cannot list or cancel orders still resting on the server, whose funds stay held until a server snapshot message exists. A dropped connection needs a reload; there is no reconnect.

Postgres integration tests use a throwaway container bound to `127.0.0.1`:

```
eval "$(scripts/test-postgres.sh)"
MONSOON_REQUIRE_POSTGRES=1 go test -race ./...
```

Without `MONSOON_TEST_DATABASE_URL` those tests skip; `MONSOON_REQUIRE_POSTGRES=1` makes them fail instead.

Server settings (all optional):

| Variable | Default | Meaning |
|---|---|---|
| `MONSOON_ADDR` | `127.0.0.1:8080` | listen address; non-loopback logs a warning (terminate TLS in front) |
| `DATABASE_URL` | unset | Postgres; in-memory stores when unset |
| `MONSOON_ORIGINS` | same-origin only | comma-separated browser origin host patterns; never `*` |
| `MONSOON_FAUCET` | off | `1` grants each new player one starting purse |
| `MONSOON_MAX_PLAYERS` | `1000` | registration cap (bots not counted) |
| `MONSOON_BOTS` | on | `off` stops the liquidity bots trading; their names stay reserved. A bot name a player registered first is never taken over: that bot does not start (logged at error), so if it is a market maker, its good has no bot liquidity |

Players register by saying hello with a new name; the welcome carries a secret shown once, which every later hello must present. If the connection drops before the welcome arrives, the secret is lost and the name stays taken; the player must register under a new name.

Hellos are rate-limited per client IP, taken from the TCP peer address, or from the header named by `MONSOON_CLIENT_IP_HEADER` when it holds a valid IP. Behind a reverse proxy without that setting every client shares the proxy's IP and one bucket; set it only for a proxy that overwrites the header (Fly's `Fly-Client-IP`), or clients can choose their own bucket. `X-Forwarded-For` is not read. The limiter forgets every IP once it tracks more than 10,000, so a flood of distinct IPs resets everyone's budget.

Secrets live only in a gitignored `.env`.

## License

MIT
