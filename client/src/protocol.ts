// Mirrors internal/adapters/inbound/ws/protocol.go.

export interface Level {
  price: number;
  qty: number;
  orders: number;
}

export interface EngineEvent {
  seq: number;
  kind: "accepted" | "rejected" | "trade" | "rested" | "cancelled";
  orderId?: number;
  coid?: string;
  side?: "buy" | "sell";
  price?: number;
  qty?: number;
  reason?: string;
  replayed?: boolean;
}

export interface Pt {
  x: number;
  y: number;
}

export interface WorldMsg {
  type: "world";
  width: number;
  height: number;
  zoneSize: number;
  ticksPerSecond: number;
  ports: { name: string; pos: Pt }[];
  routes: { from: string; to: string; sea: boolean; path: Pt[] }[];
}

export interface CaravanMsg {
  caravan: string;
  owner: string;
  from: string;
  to: string;
  pos: Pt;
  travelled: number;
  length: number;
}

export interface BandMsg {
  owner: string;
  pos: Pt;
  target: Pt;
  readyAt?: number;
}

export interface PortControl {
  port: string;
  guild: string;
  stake: number;
  taxBps: number;
}

export type Outbound =
  | WorldMsg
  | { type: "guild"; reqId?: string; guild: string; members: string[] }
  | { type: "realm"; season: string; seasonEnds: number; seaOpen: boolean; controls: PortControl[] }
  | { type: "caravans"; tick: number; zones: string[]; caravans: CaravanMsg[]; bands: BandMsg[] }
  | ({ type: "band" } & BandMsg)
  | { type: "raid"; reqId: string; caravan: string; hit: boolean; loot: Record<string, number>; readyAt: number }
  | { type: "raided"; caravan: string; by: string; loot: Record<string, number> }
  | { type: "docked"; reqId: string; port: string; cargo: Record<string, number> }
  | { type: "dispatched"; reqId: string; caravan: string; from: string; to: string; depart: number; arrive: number; pending?: boolean }
  | { type: "arrival"; caravan: string; to: string; cargo: Record<string, number> }
  | { type: "welcome"; player: string; secret?: string; port: string; ports: string[]; goods: string[] }
  | { type: "balances"; port: string; spendable: Record<string, number>; held: Record<string, number> }
  | { type: "book"; port: string; good: string; bids: Level[]; asks: Level[] }
  | { type: "ack"; reqId: string; events: EngineEvent[] }
  | { type: "trade"; port: string; good: string; seq: number; price: number; qty: number; side: "buy" | "sell" }
  | {
      type: "fill";
      port: string;
      good: string;
      seq: number;
      orderId: number;
      side: "buy" | "sell";
      price: number;
      qty: number;
      remaining: number;
    }
  | { type: "error"; reqId?: string; code: string; message: string };

export interface PlaceMsg {
  type: "place";
  reqId: string;
  port: string;
  good: string;
  coid: string;
  side: "buy" | "sell";
  orderType: "limit" | "market";
  price?: number;
  qty: number;
  budget?: number;
}

export interface CancelMsg {
  type: "cancel";
  reqId: string;
  port: string;
  good: string;
  orderId: number;
}

/** hello without a secret registers a new name; with one it logs in. */
export interface DispatchMsg {
  type: "dispatch";
  reqId: string;
  from: string;
  to: string;
  cargo: Record<string, number>;
  escorts: number;
}

export type Inbound =
  | { type: "hello"; player: string; secret?: string }
  | PlaceMsg
  | CancelMsg
  | DispatchMsg
  | { type: "watch"; x: number; y: number }
  | { type: "raise"; reqId: string; port: string }
  | { type: "steer"; reqId: string; x: number; y: number }
  | { type: "attack"; reqId: string; caravan: string }
  | { type: "dock"; reqId: string }
  | { type: "guild-create" | "guild-join"; reqId: string; guild: string }
  | { type: "guild-leave"; reqId: string }
  | { type: "claim"; reqId: string; port: string; stake: number }
  | { type: "tax"; reqId: string; port: string; bps: number };

/** A thin socket wrapper that reconnects are left to the caller for. */
export class Connection {
  private ws: WebSocket;
  constructor(url: string, onMessage: (m: Outbound) => void, onClose: () => void) {
    this.ws = new WebSocket(url);
    this.ws.addEventListener("message", (ev) => onMessage(JSON.parse(String(ev.data)) as Outbound));
    this.ws.addEventListener("close", onClose);
  }
  opened(): Promise<void> {
    if (this.ws.readyState === WebSocket.OPEN) return Promise.resolve();
    return new Promise((resolve, reject) => {
      this.ws.addEventListener("open", () => resolve(), { once: true });
      this.ws.addEventListener("error", () => reject(new Error("connection failed")), { once: true });
    });
  }
  close(): void {
    this.ws.close();
  }
  send(m: Inbound): void {
    this.ws.send(JSON.stringify(m));
  }
}
