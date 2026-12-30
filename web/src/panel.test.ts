import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, Detail } from "./api.ts";
import { dropFailed, escapeKey, links, plannerForm, queueBesidePlanner, queueCopy, rereads, revision, shown, type Escape, type Shown } from "./panel.ts";
import { headerFacts } from "./card.ts";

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
  const usage = { runs: 1, seconds: 1, usd: 1, estimated: 0, missing: 0, unknown: 0, inferred: 0, changes: 0, reworkUSD: 0 };
  const cases: [string, Detail | null, Bead | undefined, boolean, string?][] = [
    ["nothing shown yet", null, onBoard(), true],
    ["nothing shown, a read out at this revision", null, onBoard(), false, revision(onBoard())],
    ["nothing shown, a read out at another revision", null, onBoard({ seen: "h2" }), true, revision(onBoard())],
    ["nothing shown, off the board, a read out", null, undefined, false, revision(undefined)],
    ["nothing shown, a read failed at this revision", null, onBoard({ signal: "Queued" }), false, revision(onBoard())],
    ["updated again, a read out at this revision", detail, onBoard({ updated: "2026-12-08T11:00:00Z" }), false, revision(onBoard({ updated: "2026-12-08T11:00:00Z" }))],
    ["updated again, a read out at the old revision", detail, onBoard({ updated: "2026-12-08T11:00:00Z" }), true, revision(onBoard())],
    ["nothing shown, bead off the board", null, undefined, true],
    ["unchanged", detail, onBoard(), false],
    ["new run, unchanged bead", detail, onBoard({ usage }), true, revision(onBoard())],
    ["panel already has the newer run", { ...detail, usage }, onBoard(), false],
    ["unchanged, with its hash", detail, onBoard({ seen: "h1" }), false],
    ["unchanged, other fields of the board moved", detail, onBoard({ signal: "Queued", epic: "E" }), false],
    ["updated again", detail, onBoard({ updated: "2026-12-08T11:00:00Z" }), true],
    ["another hash", detail, onBoard({ seen: "h2" }), true],
    ["off the board", detail, undefined, false],
  ];
  for (const [name, d, b, want, pending] of cases) {
    await t.test(name, () => assert.equal(rereads(d, b, pending ?? null), want));
  }
});

test("queueCopy", async (t) => {
  const cases: [string, Bead, string, string][] = [
    ["shaped, waiting for room", onBoard({ canQueue: true, meetsBar: true, shaped: true }), "Shaped, waiting for room", "It joins the queue on its turn. Queue it puts it in now."],
    ["meets the bar, not shaped", onBoard({ canQueue: true, meetsBar: true }), "Waiting for you", "It meets the bar but does not join the queue by itself. Queue it puts it in now."],
    ["shaped, set aside", onBoard({ canQueue: true, setAside: true }), "Set aside until you queue it", "You said not now, so it waits for you. Queue it puts it in now."],
    ["adopts a branch", onBoard({ canQueue: true, needs: true, column: "needs-you" }), "It adopts a branch", "Queueing it finds or opens the branch's PR."],
    ["not shaped yet", onBoard({ canQueue: true, shapeFirst: true, meetsBar: true }), "Not shaped yet", "Queue it sends it to be shaped first; it then joins the queue by itself. A risk it names still waits for your Approve."],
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

test("headerFacts", async (t) => {
  const cases: [string, Bead | Detail, string][] = [
    ["a task", onBoard(), "Improve · P2"],
    ["an urgent bug", onBoard({ type: "bug", priority: 1, urgent: true }), "Fix · urgent · P1"],
    ["a feature with a size", { ...detail, type: "feature", size: "m" }, "Feature · P2 · size m"],
    ["an epic", onBoard({ type: "epic", priority: 3 }), "P3"],
  ];
  for (const [name, b, want] of cases) {
    await t.test(name, () => assert.equal(headerFacts(b), want));
  }
});

test("queueBesidePlanner", async (t) => {
  const cases: [string, Detail, boolean, boolean][] = [
    ["not ready in Shaping, Queue it shapes it first", { ...detail, column: "shaping", canQueue: true, shapeFirst: true }, true, true],
    ["not ready in Shaping, queued already", { ...detail, column: "shaping" }, true, false],
    ["ready in Shaping", { ...detail, column: "shaping", ready: true, canQueue: true, shapeFirst: true }, false, false],
    ["not ready in Later", { ...detail, column: "later", canQueue: true, shapeFirst: true }, false, false],
  ];
  for (const [name, d, form, queue] of cases) {
    await t.test(name, () => {
      assert.equal(plannerForm(d), form);
      assert.equal(queueBesidePlanner(d), queue);
    });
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

test("links", async (t) => {
  const x = { id: "x", title: "X" };
  const cases: [string, Detail, Bead | undefined, boolean, Pick<Bead, "waitsOn" | "unlocks">][] = [
    ["a newer board read wins", { ...detail, waitsOn: [x] }, onBoard({ unlocks: [x] }), true, { waitsOn: undefined, unlocks: [x] }],
    ["the board read the read began with yields to the read", detail, onBoard({ waitsOn: [x] }), false, { waitsOn: undefined, unlocks: undefined }],
    ["off the board, the read's", { ...detail, waitsOn: [x] }, undefined, true, { waitsOn: [x], unlocks: undefined }],
  ];
  for (const [name, d, b, newer, want] of cases) {
    await t.test(name, () => assert.deepEqual(links(d, b, newer), { id: d.id, title: d.title, ...want }));
  }
});

test("dropFailed", async (t) => {
  const dropping: Detail = { ...detail, dropping: true };
  const cases: [string, Detail, Bead | undefined, boolean][] = [
    ["the board's failure at the read's revision", dropping, onBoard({ seen: "h1", dropping: true, dropFailed: true }), true],
    ["the board's failure, no hash on the board", dropping, onBoard({ dropping: true, dropFailed: true }), true],
    ["the board at another revision", dropping, onBoard({ updated: "2026-12-08T11:00:00Z", dropFailed: true }), false],
    ["off the board, the read's", { ...dropping, dropFailed: true }, undefined, true],
    ["the read saw the failure first", { ...dropping, dropFailed: true }, onBoard({ seen: "h1", dropping: true }), true],
    ["the read has no hash, the board one", { ...dropping, hash: undefined }, onBoard({ seen: "h2", dropping: true, dropFailed: true }), true],
    ["the board at another hash", dropping, onBoard({ seen: "h2", dropping: true, dropFailed: true }), false],
  ];
  for (const [name, d, b, want] of cases) {
    await t.test(name, () => assert.equal(dropFailed(d, b), want));
  }
});
