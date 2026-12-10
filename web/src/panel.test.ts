import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, Detail } from "./api.ts";
import { escapeKey, queueCopy, rereads, shown, type Escape, type Shown } from "./panel.ts";

const base = {
  id: "b-1",
  title: "One",
  type: "task",
  priority: 2,
  column: "later",
  updated: "2026-12-08T10:00:00Z",
};
const onBoard = (over: Partial<Bead> = {}): Bead => ({ ...base, ...over });
const detail: Detail = { ...base, hash: "h1" };

test("rereads", async (t) => {
  const cases: [string, Detail | null, Bead | undefined, boolean][] = [
    ["nothing shown yet", null, onBoard(), true],
    ["nothing shown, bead off the board", null, undefined, true],
    ["unchanged", detail, onBoard(), false],
    ["unchanged, with its hash", detail, onBoard({ seen: "h1" }), false],
    ["unchanged, other fields of the board moved", detail, onBoard({ signal: "Queued", epic: "E" }), false],
    ["updated again", detail, onBoard({ updated: "2026-12-08T11:00:00Z" }), true],
    ["another hash", detail, onBoard({ seen: "h2" }), true],
    ["off the board", detail, undefined, false],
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

test("shown", async (t) => {
  const b = onBoard({ signal: "Queued" });
  const cases: [string, Detail | null, Bead | undefined, Shown][] = [
    ["no detail, on the board", null, b, { bead: b, acts: false }],
    ["no detail, off the board", null, undefined, { bead: null, acts: false }],
    ["detail arrived", detail, b, { bead: detail, acts: true }],
    ["detail arrived, off the board", detail, undefined, { bead: detail, acts: true }],
  ];
  for (const [name, d, entry, want] of cases) {
    await t.test(name, () => assert.deepEqual(shown(d, entry), want));
  }
});

test("escapeKey", async (t) => {
  const cases: [string, boolean, boolean, boolean, Escape][] = [
    ["elsewhere", false, false, false, "close"],
    ["elsewhere, a move out", false, true, false, "stay"],
    ["in a text box", true, false, false, "blur"],
    ["in a text box, a move out", true, true, false, "blur"],
    ["held down, after leaving a text box", false, false, true, "stay"],
    ["held down, in a text box", true, false, true, "stay"],
  ];
  for (const [name, inTextField, busy, repeat, want] of cases) {
    await t.test(name, () => assert.equal(escapeKey(inTextField, busy, repeat), want));
  }
});
