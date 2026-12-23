// Coin amounts travel as integer cowries (100 per coin). These helpers
// convert to and from the text a person types, without floating point.

export const COWRIES_PER_COIN = 100;

/** Parses "12", "12.5" or "12.50" into cowries. Returns null if invalid. */
export function parseCoins(text: string): number | null {
  const m = /^\s*(\d{1,9})(?:\.(\d{1,2}))?\s*$/.exec(text);
  if (!m) return null;
  const whole = Number(m[1]);
  const frac = Number((m[2] ?? "").padEnd(2, "0"));
  return whole * COWRIES_PER_COIN + frac;
}

/** Formats cowries as coins with two decimals, e.g. 1250 -> "12.50". */
export function formatCoins(cowries: number): string {
  const sign = cowries < 0 ? "-" : "";
  const abs = Math.abs(cowries);
  const whole = Math.trunc(abs / COWRIES_PER_COIN);
  const frac = String(abs % COWRIES_PER_COIN).padStart(2, "0");
  return `${sign}${whole}.${frac}`;
}

/** Parses a positive whole quantity. */
export function parseQty(text: string): number | null {
  const m = /^\s*(\d{1,7})\s*$/.exec(text);
  if (!m) return null;
  const n = Number(m[1]);
  return n > 0 ? n : null;
}
