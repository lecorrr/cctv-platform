import assert from "node:assert/strict";
import { test } from "node:test";
import { nearest } from "../src/search.ts";

test("a recording with a gap plays the part with the vehicle in it, or the one next to it", () => {
  const at = (second: number) => `2026-12-23T13:01:${String(second).padStart(2, "0")}Z`;
  const parts = [{ starts_at: at(0), ends_at: at(10) }, { starts_at: at(25), ends_at: at(40) }];
  for (const [moment, part] of [[5, 0], [10, 0], [12, 0], [24, 1], [30, 1], [50, 1]] as const) {
    assert.equal(nearest(parts, Date.parse(at(moment))), parts[part], `the vehicle passed at ${moment}`);
  }
  assert.equal(nearest([], 0), undefined);
});
