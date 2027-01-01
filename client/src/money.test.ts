import { test } from "node:test";
import assert from "node:assert/strict";
import { formatCoins, parseCoins, parseQty } from "./money.ts";

test("parseCoins reads whole and fractional coins as integer cowries", () => {
  const ok: Array<[string, number]> = [
    ["12", 1200], ["12.5", 1250], ["12.50", 1250], ["0.05", 5], [" 7 ", 700], ["999999999", 99_999_999_900],
  ];
  for (const [text, want] of ok) assert.equal(parseCoins(text), want, text);
});

test("parseCoins rejects anything else", () => {
  for (const text of ["", "12.505", "12.", ".5", "-1", "1e9", "1000000000", "1,000", "abc", "0x10"]) {
    assert.equal(parseCoins(text), null, JSON.stringify(text));
  }
});

test("formatCoins prints two decimals", () => {
  const cases: Array<[number, string]> = [[5, "0.05"], [1250, "12.50"], [0, "0.00"], [-5, "-0.05"], [-1250, "-12.50"]];
  for (const [cowries, want] of cases) assert.equal(formatCoins(cowries), want, String(cowries));
});

test("parseQty takes positive whole quantities", () => {
  assert.equal(parseQty("3"), 3);
  for (const text of ["0", "-1", "1.5", "", "12345678"]) assert.equal(parseQty(text), null, text);
});
