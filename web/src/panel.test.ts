import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, Detail } from "./api.ts";
import { queueCopy, rereads } from "./panel.ts";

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

test("queueCopy", async (t) => {
  const cases: [string, Bead, string, string][] = [
    ["shaped, waiting for room", onBoard({ canQueue: true, meetsBar: true, shaped: true }), "Shaped, waiting for room", "It joins the queue on its turn. Queue it puts it in now."],
    ["meets the bar, not shaped", onBoard({ canQueue: true, meetsBar: true }), "Waiting for you", "It meets the bar but does not join the queue by itself. Queue it puts it in now."],
    ["shaped, set aside", onBoard({ canQueue: true, setAside: true }), "Set aside until you queue it", "You said not now, so it waits for you. Queue it puts it in now."],
    ["adopts a branch", onBoard({ canQueue: true, needs: true, column: "needs-you" }), "It adopts a branch", "Queueing it finds or opens the branch's PR."],
  ];
  for (const [name, b, heading, lede] of cases) {
    await t.test(name, () => assert.deepEqual(queueCopy(b), { heading, lede }));
  }
});
