import { Application, Container, Graphics, Text } from "pixi.js";
import type { BandMsg, CaravanMsg, WorldMsg } from "./protocol";

const LAND = 0x23382a;
const SEA = 0x0e2433;
const ROAD = 0xb08a5a;
const LANE = 0x5fa8c9;
const INK = 0xe8e2d0;
const MINE = 0xf2c14e;
const OTHER = 0xd9734e;
const BAND = 0xc04060;

/** Draws the coast: ports, roads, sea lanes and caravans, in map metres
 * scaled to the canvas. Clicking asks to watch that spot. */
export class MapView {
  private app = new Application();
  private caravans = new Container();
  private ready: Promise<void>;
  private scale = 1;
  private world: WorldMsg | null = null;
  readonly width = 640;
  readonly height = 384;

  constructor(host: HTMLElement, onWatch: (x: number, y: number) => void) {
    this.ready = this.app.init({ background: SEA, width: this.width, height: this.height, antialias: true }).then(() => {
      host.appendChild(this.app.canvas);
      this.app.canvas.addEventListener("click", (ev) => {
        if (!this.world) return;
        const r = this.app.canvas.getBoundingClientRect();
        onWatch(Math.round((ev.clientX - r.left) / this.scale), Math.round((ev.clientY - r.top) / this.scale));
      });
    });
  }

  async setWorld(w: WorldMsg): Promise<void> {
    await this.ready;
    this.world = w;
    this.scale = Math.min(this.width / w.width, this.height / w.height);
    const s = this.scale;
    const g = new Graphics();
    // A land mass west of the lanes; the rest is sea. Plain shapes only.
    g.poly([0, 0, w.width * 0.55 * s, 0, w.width * 0.35 * s, this.height, 0, this.height]).fill(LAND);
    for (const r of w.routes) {
      const [first, ...rest] = r.path;
      if (!first) continue;
      g.moveTo(first.x * s, first.y * s);
      for (const p of rest) g.lineTo(p.x * s, p.y * s);
      g.stroke({ color: r.sea ? LANE : ROAD, width: r.sea ? 2 : 3, alpha: 0.8 });
    }
    for (let z = w.zoneSize; z < w.width; z += w.zoneSize) g.moveTo(z * s, 0).lineTo(z * s, this.height);
    for (let z = w.zoneSize; z < w.height; z += w.zoneSize) g.moveTo(0, z * s).lineTo(this.width, z * s);
    g.stroke({ color: INK, width: 1, alpha: 0.08 });
    const labels = new Container();
    for (const p of w.ports) {
      g.circle(p.pos.x * s, p.pos.y * s, 7).fill(INK);
      const t = new Text({ text: p.name, style: { fill: INK, fontSize: 13, fontFamily: "Georgia, serif" } });
      t.position.set(p.pos.x * s + 10, p.pos.y * s - 8);
      labels.addChild(t);
    }
    this.app.stage.removeChildren();
    this.app.stage.addChild(g, labels, this.caravans);
  }

  /** Metres on the map per canvas pixel. */
  metresPerPixel(): number {
    return 1 / this.scale;
  }

  async render(list: CaravanMsg[], bands: BandMsg[], me: string): Promise<void> {
    await this.ready;
    const s = this.scale;
    this.caravans.removeChildren().forEach((c) => c.destroy());
    const g = new Graphics();
    for (const c of list) {
      g.rect(c.pos.x * s - 4, c.pos.y * s - 4, 8, 8).fill(c.owner === me ? MINE : OTHER);
    }
    for (const b of bands) {
      const x = b.pos.x * s;
      const y = b.pos.y * s;
      if (b.owner === me && (b.target.x !== b.pos.x || b.target.y !== b.pos.y)) {
        g.moveTo(x, y).lineTo(b.target.x * s, b.target.y * s).stroke({ color: BAND, width: 1, alpha: 0.6 });
      }
      g.poly([x, y - 7, x + 6, y + 5, x - 6, y + 5]).fill(BAND);
      if (b.owner === me) g.circle(x, y, 10).stroke({ color: MINE, width: 2 });
    }
    this.caravans.addChild(g);
  }
}
