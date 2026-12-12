import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, LineRow, LineSnapshot, RepoBeads } from "./api.ts";
import { lineHeader, lineRows, mergeLine, mergeSignal, staleText } from "./mergeline.ts";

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
const bead = (id: string, atMerge = true): Bead =>
  ({ id, title: id, type: "task", priority: 2, column: "building", stage: "merge", atMerge, updated: "" });
const repo = (beads: Bead[], line?: LineSnapshot): RepoBeads =>
  ({ name: "r", read: 1, goals: [], idle: [], beads, line });

test("shows each dispatcher decision, including reasons in its own words", () => {
  const cases: [LineRow["next"], string][] = [
    ["merge", "Merges next"], ["queue", "Sent to GitHub’s merge queue"],
    ["update", "Updating from main"], ["restart", "Restarting CI"],
    ["ready", "Ready for manual merge"], ["ci", "Waiting for CI"],
    ["wait", "Release in progress"], ["behind", "Waiting for #12"],
    ["held", "Line on hold"], ["triage", "Investigating failed checks"],
    ["lead", "Needs your attention"], ["other", "In progress"],
  ];
  for (const [next, expected] of cases) {
    const row = pr("b", 13, { next, reason: next === "wait" ? "Release in progress" : undefined });
    const data = lineRows(snap({ line: [pr("a", 12), row] })).line[1];
    assert.equal(data.next, expected);
    assert.equal(data.waitingFor?.id, next === "behind" ? "a" : undefined);
  }
});

test("approval, main and CI describe the PR even when its place is behind another", () => {
  const { line } = lineRows(snap({ line: [
    pr("a", 12, { main: "updating", next: "update" }),
    pr("b", 13, { main: "behind", ci: "running", next: "behind" }),
    pr("c", 14, { approved: false, ci: "fail", next: "behind" }),
  ] }));
  assert.deepEqual(line.map((r) => r.checks.map((c) => c.text)), [
    ["Approved", "Updating branch", "CI passed"],
    ["Approved", "Behind main", "CI running"],
    ["Not approved", "Up to date", "CI failed"],
  ]);
  assert.equal(line[0].pr, "#12");
  assert.equal(line[0].url, "https://github.com/o/r/pull/12");
  assert.deepEqual(line.map((r) => r.place), [1, 2, 3]);
});

test("a PR waiting for main has no place and keeps the reason for the wait", () => {
  const reason = "every failed check fails on main too";
  const s = snap({ outside: [pr("c", 14, { ci: "mainRed", next: "outside", reason })] });
  const result = mergeLine(repo([bead("c")], s), t0)!;
  assert.equal(result.outside[0].checks[2].text, "CI also failing on main");
  assert.equal(result.outside[0].reason, reason);
  assert.equal(result.byID.get("c")?.row?.place, undefined);
  assert.equal(mergeSignal(result.byID.get("c")), "Waiting for main");
});

test("an old or held snapshot never announces an imminent merge", () => {
  const s = snap({ line: [pr("a", 12)] });
  assert.equal(staleText(s, t0 + 4 * 60000), undefined);
  assert.equal(staleText(s, t0 + 4 * 3600000), "Last update 4 hr ago");
  assert.equal(staleText(s, t0 + 48 * 3600000), "Last update 2 d ago");
  const old = mergeLine(repo([bead("a")], s), t0 + 12 * 60000 + 5000)!;
  assert.equal(old.summary, "Last update 12 min ago");
  assert.equal(mergeSignal(old.byID.get("a")), old.summary);
  const held = mergeLine(repo([bead("a")], { ...s, held: ["x"] }), t0)!;
  assert.equal(held.summary, "Line on hold");
  assert.deepEqual(held.held, ["x"]);
  assert.equal(mergeSignal(held.byID.get("a")), "Line on hold");
});

test("new PRs await a snapshot and cannot inherit an old PR's place", () => {
  const current = { ...bead("a"), pr: "https://github.com/o/r/pull/99" };
  const s = snap({ line: [pr("a", 12)] });
  for (const snapshot of [s, undefined]) {
    const data = mergeLine(repo([current], snapshot), t0)!;
    assert.deepEqual(data.pending, [current]);
    assert.equal(data.byID.get("a")?.row, undefined);
    assert.equal(data.summary, snapshot ? "Awaiting a new merge order" : "Awaiting merge update");
  }
  assert.equal(mergeLine(repo([bead("a", false)], s), t0), undefined);
  assert.equal(mergeLine(repo([], s), t0), undefined);
});

test("the header says whether auto-merge and GitHub's queue are on", () => {
  assert.match(lineHeader(snap({ autoMerge: false })), /^Auto-merge off · Updated /);
  assert.match(lineHeader(snap({ mergeQueue: true })), /^Auto-merge on · GitHub merge queue · Updated /);
});

test("only current PRs that actually need the lead are called out", () => {
  const s = snap({ autoMerge: false, mergeQueue: true, line: [
    pr("ready", 1, { next: "ready" }), pr("needs", 2, { next: "lead" }),
    pr("queued", 4, { next: "queue" }),
  ] });
  const beads = [bead("ready"), bead("needs"), bead("queued"), bead("old", false)];
  const data = mergeLine(repo(beads, s), t0)!;
  assert.deepEqual(data.attention.map((r) => r.id), ["ready", "needs"]);
  assert.deepEqual(mergeLine(repo(beads, s), t0 + 600_000)!.attention, []);
  assert.deepEqual(mergeLine(repo(beads, { ...s, held: ["x"] }), t0)!.attention, []);
});

test("when the head leaves before the next snapshot, retain the recorded order without claiming the PR still blocks", () => {
  const s = snap({ line: [pr("a", 1, { next: "ready" }), pr("b", 2, { next: "behind" })] });
  const initial = mergeLine(repo([bead("a"), bead("b")], s), t0)!;
  assert.deepEqual(initial.behind.map((r) => r.id), ["b"]);
  const after = mergeLine(repo([bead("a", false), bead("b")], s), t0)!;
  assert.deepEqual(after.behind, []);
  assert.deepEqual(after.attention, []);
  assert.equal(mergeSignal(after.byID.get("b")), "Awaiting a new merge order");
  assert.equal(after.byID.get("b")!.row!.place, 2);
});
