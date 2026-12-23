import { Application, Container, Graphics, Text } from "pixi.js";
import type { Level } from "./protocol";
import { formatCoins } from "./money";

// Palette: monsoon sea at dusk. Bids are lantern green, asks are clay red.
const SEA = 0x0e2433;
const BID = 0x5fbf8f;
const ASK = 0xd9734e;
const INK = 0xe8e2d0;
const GRID = 0x1f3d52;

const ROWS = 10;

/** Draws the order book as a depth ladder with a small harbour scene. */
export class BookView {
  private app = new Application();
  private layer = new Container();
  private ready: Promise<void>;
  private width = 640;
  private height = 420;

  constructor(host: HTMLElement) {
    this.ready = this.app
      .init({ background: SEA, width: this.width, height: this.height, antialias: true })
      .then(() => {
        host.appendChild(this.app.canvas);
        this.app.stage.addChild(this.scenery(), this.layer);
      });
  }

  private scenery(): Container {
    const c = new Container();
    const g = new Graphics();
    // Waves along the bottom and a dhow sail, all plain shapes.
    for (let x = 0; x < this.width; x += 40) {
      g.moveTo(x, this.height - 18).quadraticCurveTo(x + 10, this.height - 26, x + 20, this.height - 18);
      g.quadraticCurveTo(x + 30, this.height - 10, x + 40, this.height - 18);
    }
    g.stroke({ color: GRID, width: 2 });
    g.poly([this.width - 70, this.height - 40, this.width - 30, this.height - 40, this.width - 40, this.height - 30, this.width - 62, this.height - 30]).fill(0x6b4a2b);
    g.poly([this.width - 52, this.height - 44, this.width - 52, this.height - 92, this.width - 26, this.height - 50]).fill(INK);
    c.addChild(g);
    return c;
  }

  async render(good: string, bids: Level[], asks: Level[]): Promise<void> {
    await this.ready;
    this.layer.removeChildren().forEach((ch) => ch.destroy());
    const rowH = (this.height - 90) / (ROWS * 2);
    const mid = this.width / 2;
    const maxQty = Math.max(1, ...bids.map((l) => l.qty), ...asks.map((l) => l.qty));
    const scale = (mid - 90) / maxQty;

    const title = new Text({ text: `${good} book`, style: { fill: INK, fontSize: 16, fontFamily: "Georgia, serif" } });
    title.position.set(12, 8);
    this.layer.addChild(title);

    const g = new Graphics();
    const label = (text: string, x: number, y: number, color: number) => {
      const t = new Text({ text, style: { fill: color, fontSize: 12, fontFamily: "Menlo, monospace" } });
      t.position.set(x, y);
      this.layer.addChild(t);
    };
    // Asks on top (best ask nearest the middle), bids below.
    asks.slice(0, ROWS).forEach((l, i) => {
      const y = 36 + (ROWS - 1 - i) * rowH;
      g.rect(mid, y, l.qty * scale, rowH - 2).fill(ASK);
      label(formatCoins(l.price), mid - 80, y, ASK);
      label(String(l.qty), mid + l.qty * scale + 6, y, INK);
    });
    bids.slice(0, ROWS).forEach((l, i) => {
      const y = 36 + (ROWS + i) * rowH;
      g.rect(mid, y, l.qty * scale, rowH - 2).fill(BID);
      label(formatCoins(l.price), mid - 80, y, BID);
      label(String(l.qty), mid + l.qty * scale + 6, y, INK);
    });
    g.moveTo(16, 36 + ROWS * rowH - 1).lineTo(this.width - 16, 36 + ROWS * rowH - 1).stroke({ color: GRID, width: 1 });
    const bestBid = bids[0];
    const bestAsk = asks[0];
    if (bestBid && bestAsk) {
      label(`spread ${formatCoins(bestAsk.price - bestBid.price)}`, 16, 36 + ROWS * rowH - 16, INK);
    }
    this.layer.addChildAt(g, 0);
  }
}
