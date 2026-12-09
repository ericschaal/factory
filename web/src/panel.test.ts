import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, Detail } from "./api.ts";
import { rereads } from "./panel.ts";

const onBoard = (over: Partial<Bead> = {}): Bead => ({
  id: "b-1",
  title: "One",
  type: "task",
  priority: 2,
  column: "later",
  updated: "2026-12-08T10:00:00Z",
  ...over,
});
const shown: Detail = { ...onBoard(), hash: "h1" };

test("rereads", async (t) => {
  const cases: [string, Detail | null, Bead | undefined, boolean][] = [
    ["nothing shown yet", null, onBoard(), true],
    ["nothing shown, bead off the board", null, undefined, true],
    ["unchanged", shown, onBoard(), false],
    ["unchanged, with its hash", shown, onBoard({ seen: "h1" }), false],
    ["unchanged, other fields of the board moved", shown, onBoard({ signal: "Queued", epic: "E" }), false],
    ["updated again", shown, onBoard({ updated: "2026-12-08T11:00:00Z" }), true],
    ["another hash", shown, onBoard({ seen: "h2" }), true],
    ["off the board", shown, undefined, false],
  ];
  for (const [name, d, b, want] of cases) {
    await t.test(name, () => assert.equal(rereads(d, b), want));
  }
});
