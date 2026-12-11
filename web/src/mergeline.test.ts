import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, LineRow, LineSnapshot } from "./api.ts";
import { heldText, lineHeader, linePlaces, lineRows, showLine, staleText } from "./mergeline.ts";

const t0 = Date.parse("2026-12-08T10:00:00Z");
const pr = (id: string, n: number, over: Partial<LineRow> = {}): LineRow => ({
  id,
  title: id,
  pr: n,
  url: `https://github.com/o/r/pull/${n}`,
  approved: true,
  main: "current",
  ci: "pass",
  next: "merge",
  ...over,
});
const snap = (over: Partial<LineSnapshot> = {}): LineSnapshot => ({
  v: 1,
  time: new Date(t0).toISOString(),
  autoMerge: true,
  mergeQueue: false,
  line: [],
  outside: [],
  ...over,
});
const texts = (r: { chips: { text: string }[]; next: string }) => [...r.chips.map((c) => c.text), r.next];

test("the head updating from main", () => {
  const { line } = lineRows(snap({ line: [pr("a", 12, { main: "updating", next: "update" })] }));
  assert.deepEqual(texts(line[0]), ["✓ approved", "updating from main", "CI passed", "updating from main"]);
  assert.equal(line[0].pr, "#12");
});

test("the head ready with auto-merge off links to the PR", () => {
  const { line } = lineRows(snap({ autoMerge: false, line: [pr("a", 12, { next: "ready" })] }));
  assert.deepEqual(texts(line[0]), ["✓ approved", "✓ up to date", "CI passed", "ready, merge it yourself"]);
  assert.equal(line[0].url, "https://github.com/o/r/pull/12");
});

test("a second PR waits for the head", () => {
  const { line } = lineRows(snap({ line: [pr("a", 12), pr("b", 13, { main: "behind", ci: "running", next: "behind" })] }));
  assert.deepEqual(texts(line[1]), ["✓ approved", "behind main", "CI running", "waits for #12"]);
  assert.deepEqual([...linePlaces(snap({ line: [pr("a", 12), pr("b", 13)] }))], [["a", 1], ["b", 2]]);
});

test("a PR outside the line because main is red", () => {
  const s = snap({ outside: [pr("c", 14, { ci: "mainRed", next: "outside", reason: "every failed check fails on main too" })] });
  const { outside } = lineRows(s);
  assert.deepEqual(texts(outside[0]), ["✓ approved", "✓ up to date", "red, also red on main", "every failed check fails on main too"]);
  assert.equal(linePlaces(s).has("c"), false);
});

test("a stale snapshot says when it was last seen", () => {
  assert.equal(staleText(snap(), t0 + 4 * 60000), undefined);
  assert.equal(staleText(snap(), t0 + 12 * 60000 + 5000), "last seen 12 min ago");
});

test("a held line says why", () => {
  assert.equal(heldText(snap()), undefined);
  assert.equal(heldText(snap({ held: ["x-1"] })), "Held: x-1 could not be observed");
});

test("the block shows only with beads at the merge stage", () => {
  const b = (stage: Bead["stage"], atMerge: boolean): Bead => ({ id: "a", title: "a", type: "task", priority: 2, column: "building", stage, atMerge, updated: "" });
  assert.equal(showLine(snap(), [b("merge", true)]), true);
  assert.equal(showLine(snap(), [b("review", false)]), false);
  // Approved and back in CI: shown at merge, but not in the line.
  assert.equal(showLine(snap(), [b("merge", false)]), false);
  assert.equal(showLine(undefined, [b("merge", true)]), false);
});

test("the header says whether auto-merge is on", () => {
  assert.match(lineHeader(snap({ autoMerge: false })), /^auto-merge off · as of /);
  assert.match(lineHeader(snap({ mergeQueue: true })), /^auto-merge on · merge queue · as of /);
});

test("the head whose checks are restarted", () => {
  const { line } = lineRows(snap({ line: [pr("a", 12, { ci: "running", next: "restart" })] }));
  assert.deepEqual(texts(line[0]), ["✓ approved", "✓ up to date", "CI running", "restarting CI"]);
});
