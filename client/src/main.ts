import "./style.css";
import { BookView } from "./bookview";
import { MapView } from "./mapview";
import { formatCoins, parseCoins, parseQty } from "./money";
import { Connection, type Level, type Outbound } from "./protocol";

const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;

interface OpenOrder {
  id: number;
  port: string;
  good: string;
  side: string;
  price: number;
  qty: number;
}

// Order ids are per book, so books and orders are keyed by port/good.
const key = (port: string, good: string, id?: number) => (id === undefined ? `${port}/${good}` : `${port}/${good}/${id}`);

const state = {
  player: "",
  ports: [] as string[],
  goods: [] as string[],
  port: "",
  selected: "RICE",
  books: new Map<string, { bids: Level[]; asks: Level[] }>(),
  balances: new Map<string, { spendable: Record<string, number>; held: Record<string, number> }>(),
  orders: new Map<string, OpenOrder>(),
  pending: new Map<string, { port: string; good: string }>(), // reqId -> book
  reqSeq: 0,
};

let conn: Connection | null = null;
let view: BookView | null = null;
let map: MapView | null = null;

function wsURL(): string {
  const configured = import.meta.env.VITE_WS_URL as string | undefined;
  if (configured) return configured;
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  return `${proto}//${location.host}/ws`;
}

function nextReq(port: string, good: string): string {
  const id = String(++state.reqSeq);
  state.pending.set(id, { port, good });
  return id;
}

function coid(): string {
  return `${Date.now().toString(36)}-${Math.floor(Math.random() * 1e6).toString(36)}`;
}

function renderPorts(): void {
  $("ports").replaceChildren(
    ...state.ports.map((p) => {
      const li = document.createElement("li");
      li.textContent = p;
      li.className = p === state.port ? "selected" : "";
      li.onclick = () => {
        state.port = p;
        renderPorts();
        renderGoods();
        renderBook();
        renderBalances();
        renderDispatch();
      };
      return li;
    }),
  );
}

function renderGoods(): void {
  const ul = $("goods");
  ul.replaceChildren(
    ...state.goods.map((g) => {
      const li = document.createElement("li");
      li.textContent = g;
      li.className = g === state.selected ? "selected" : "";
      li.onclick = () => {
        state.selected = g;
        renderGoods();
        renderBook();
      };
      return li;
    }),
  );
  $("ticket-title").textContent = `Order ${state.selected} at ${state.port}`;
}

function renderBook(): void {
  const b = state.books.get(key(state.port, state.selected)) ?? { bids: [], asks: [] };
  void view?.render(`${state.selected} @ ${state.port}`, b.bids, b.asks);
}

function renderBalances(): void {
  const { spendable, held } = state.balances.get(state.port) ?? { spendable: {}, held: {} };
  const assets = Array.from(new Set([...Object.keys(spendable), ...Object.keys(held)])).sort();
  const fmt = (a: string, v: number | undefined) => (v === undefined ? "" : a === "COIN" ? formatCoins(v) : String(v));
  const row = (tag: "th" | "td", cells: string[]) => {
    const tr = document.createElement("tr");
    cells.forEach((text, i) => {
      const cell = document.createElement(tag);
      cell.textContent = text;
      if (tag === "td" && i === 2) cell.className = "held";
      tr.appendChild(cell);
    });
    return tr;
  };
  // Server strings go in as text, never markup.
  $("balances").replaceChildren(
    row("th", ["", "free", "held"]),
    ...assets.map((a) => row("td", [a, fmt(a, spendable[a]), fmt(a, held[a])])),
  );
}

function renderOrders(): void {
  const ul = $("orders");
  ul.replaceChildren(
    ...Array.from(state.orders.values()).map((o) => {
      const li = document.createElement("li");
      li.textContent = `${o.port} ${o.good} ${o.side} ${o.qty} @ ${formatCoins(o.price)} `;
      const btn = document.createElement("button");
      btn.textContent = "cancel";
      btn.onclick = () =>
        conn?.send({ type: "cancel", reqId: nextReq(o.port, o.good), port: o.port, good: o.good, orderId: o.id });
      li.appendChild(btn);
      return li;
    }),
  );
}

function tape(text: string): void {
  const el = $("tape");
  const line = document.createElement("div");
  line.textContent = text;
  el.prepend(line);
  while (el.childElementCount > 30) el.lastElementChild?.remove();
}

function onMessage(m: Outbound): void {
  switch (m.type) {
    case "welcome":
      if (m.secret) {
        // Shown once by the server: keep it so this browser can log back in.
        localStorage.setItem(secretKey(m.player), m.secret);
        $("secret-value").textContent = m.secret;
        $("secret-note").hidden = false;
      }
      state.player = m.player;
      state.goods = m.goods;
      if (!state.goods.includes(state.selected) && state.goods[0] !== undefined) state.selected = state.goods[0];
      state.ports = m.ports;
      state.port = m.port;
      $("who").textContent = m.player;
      $("login").hidden = true;
      $("app").hidden = false;
      renderPorts();
      renderGoods();
      break;
    case "world":
      void map?.setWorld(m);
      renderDispatch();
      break;
    case "caravans":
      void map?.render(m.caravans, state.player);
      $("caravan-count").textContent = `${m.caravans.length} caravans in view`;
      break;
    case "dispatched":
      if (m.pending) {
        // The server is still loading it; sending again could ship twice.
        $("dispatch-msg").textContent = `${m.caravan} is loading; do not send it again`;
        break;
      }
      tape(`caravan ${m.caravan} left ${m.from} for ${m.to}`);
      $("dispatch-msg").textContent = `${m.caravan} on the way, ${Math.ceil((m.arrive - m.depart) / 20)} s`;
      break;
    case "arrival":
      tape(`caravan ${m.caravan} unloaded ${Object.entries(m.cargo).map(([a, n]) => `${n} ${a}`).join(", ")} at ${m.to}`);
      break;
    case "balances":
      state.balances.set(m.port, { spendable: m.spendable, held: m.held });
      if (m.port === state.port) renderBalances();
      break;
    case "book":
      state.books.set(key(m.port, m.good), { bids: m.bids, asks: m.asks });
      if (m.port === state.port && m.good === state.selected) renderBook();
      break;
    case "trade":
      if (m.port === state.port) tape(`${m.good} ${m.side === "buy" ? "▲" : "▼"} ${m.qty} @ ${formatCoins(m.price)}`);
      break;
    case "fill": {
      tape(`you ${m.side} ${m.qty} ${m.good} @ ${formatCoins(m.price)} in ${m.port}`);
      const k = key(m.port, m.good, m.orderId);
      const o = state.orders.get(k);
      if (o && m.remaining === 0) state.orders.delete(k);
      else if (o) o.qty = m.remaining;
      renderOrders();
      break;
    }
    case "ack": {
      const book = state.pending.get(m.reqId);
      state.pending.delete(m.reqId);
      if (!book) break;
      const { port, good } = book;
      for (const e of m.events) {
        if (e.kind === "rested" && e.orderId !== undefined) {
          const o = { id: e.orderId, port, good, side: e.side ?? "", price: e.price ?? 0, qty: e.qty ?? 0 };
          state.orders.set(key(port, good, e.orderId), o);
        }
        if (e.kind === "cancelled" && e.orderId !== undefined) state.orders.delete(key(port, good, e.orderId));
        if (e.kind === "rejected") $("order-msg").textContent = `rejected: ${e.reason}`;
      }
      renderOrders();
      break;
    }
    case "error":
      if (m.reqId !== undefined) state.pending.delete(m.reqId);
      if (!state.player) {
        $("login-error").textContent = m.message;
        if (m.code === "bad-credentials" && usedSavedSecret) {
          // The server does not know this browser's saved secret (e.g. a
          // fresh local server): forget it so the next try registers anew.
          localStorage.removeItem(secretKey(lastName));
          $("login-error").textContent = "saved secret rejected and forgotten; enter your secret or try again";
        }
        if (m.code === "name-taken" || m.code === "bad-credentials") $("secret").focus();
      }
      else if (m.reqId?.startsWith("d")) $("dispatch-msg").textContent = `${m.code}: ${m.message}`;
      else $("order-msg").textContent = `${m.code}: ${m.message}`;
      break;
  }
}

let lastName = "";
let usedSavedSecret = false;

function secretKey(name: string): string {
  return `monsoon.secret.${name}`;
}

async function login(name: string, typedSecret: string): Promise<void> {
  if (!/^[a-z0-9_-]{1,64}$/.test(name)) {
    $("login-error").textContent = "use a-z, 0-9, - or _";
    return;
  }
  conn?.close(); // a failed earlier attempt
  // Late events from a superseded socket are ignored.
  const c: Connection = new Connection(
    wsURL(),
    (m) => {
      if (c === conn) onMessage(m);
    },
    () => {
      if (c === conn) $("order-msg").textContent = "disconnected; reload to rejoin";
    },
  );
  conn = c;
  try {
    await c.opened();
  } catch {
    if (c === conn) $("login-error").textContent = "cannot reach the exchange";
    return;
  }
  if (c !== conn) return;
  view ??= new BookView($("stage"));
  map ??= new MapView($("map"), (x, y) => conn?.send({ type: "watch", x, y }));
  const saved = localStorage.getItem(secretKey(name));
  const secret = typedSecret || saved || undefined;
  lastName = name;
  usedSavedSecret = !typedSecret && saved !== null;
  c.send(secret ? { type: "hello", player: name, secret } : { type: "hello", player: name });
}

$("login-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  void login($<HTMLInputElement>("name").value.trim(), $<HTMLInputElement>("secret").value.trim());
});

// ?player=name logs in directly (with this browser's saved secret, if any),
// for quick local testing. Dev builds only: in production a shared link
// would otherwise register names in visitors' browsers.
const preset = import.meta.env.DEV ? new URLSearchParams(location.search).get("player") : null;
if (preset) void login(preset, "");

$("order-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const form = ev.target as HTMLFormElement;
  const side = (form.elements.namedItem("side") as RadioNodeList).value as "buy" | "sell";
  const orderType = (form.elements.namedItem("otype") as RadioNodeList).value as "limit" | "market";
  const qty = parseQty($<HTMLInputElement>("qty").value);
  if (qty === null) return void ($("order-msg").textContent = "quantity must be a whole number above 0");
  const { port, selected: good } = state;
  const msg = { type: "place" as const, reqId: nextReq(port, good), port, good, coid: coid(), side, orderType, qty };
  if (orderType === "limit") {
    const price = parseCoins($<HTMLInputElement>("price").value);
    if (price === null || price === 0) return void ($("order-msg").textContent = "price like 12.50");
    conn?.send({ ...msg, price });
  } else if (side === "buy") {
    const budget = parseCoins($<HTMLInputElement>("budget").value);
    if (budget === null || budget === 0) return void ($("order-msg").textContent = "budget like 50.00");
    conn?.send({ ...msg, budget });
  } else {
    conn?.send(msg);
  }
  $("order-msg").textContent = "sent";
});

function renderDispatch(): void {
  const to = $<HTMLSelectElement>("dispatch-to");
  to.replaceChildren(...state.ports.filter((p) => p !== state.port).map((p) => new Option(p, p)));
  const good = $<HTMLSelectElement>("dispatch-good");
  if (good.options.length === 0) good.replaceChildren(...state.goods.map((g) => new Option(g, g)));
  $("dispatch-from").textContent = state.port;
}

$("dispatch-form").addEventListener("submit", (ev) => {
  ev.preventDefault();
  const qty = parseQty($<HTMLInputElement>("dispatch-qty").value);
  if (qty === null) return void ($("dispatch-msg").textContent = "quantity must be a whole number above 0");
  const good = $<HTMLSelectElement>("dispatch-good").value;
  const reqId = `d${++state.reqSeq}`;
  conn?.send({ type: "dispatch", reqId, from: state.port, to: $<HTMLSelectElement>("dispatch-to").value, cargo: { [good]: qty } });
  $("dispatch-msg").textContent = "loading";
});
