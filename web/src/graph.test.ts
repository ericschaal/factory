import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, RepoBeads } from "./api.ts";
import {
  chainOf,
  compareBeads,
  compareBuilding,
  compareQueued,
  depState,
  foldChain,
  groupShaping,
  nextToLand,
  orderLater,
  relationLabels,
  relationOf,
  selectedGoals,
  stageIndex,
  stripCounts,
  waitGroupRelation,
  waitSentence,
  waitsOnText,
} from "./graph.ts";

const bead = (id: string, over: Partial<Bead> = {}): Bead => ({
  id,
  title: id,
  type: "task",
  priority: 2,
  column: "later",
  updated: "2026-12-08T10:00:00Z",
  ...over,
});

const schema = { id: "a", title: "Schema" };
const auth = { id: "b", title: "Auth fix" };
const missing = { id: "c", title: "API" };
const deps = new Map([
  [schema.id, bead(schema.id, { column: "building", stage: "review" })],
  [auth.id, bead(auth.id, { column: "queued", place: 3 })],
]);

test("depState looks up the current board state by id", async (t) => {
  const cases: [string, Partial<Bead> | null, string][] = [
    ["build", { column: "building", stage: "build" }, "in build"],
    ["CI", { column: "building", stage: "ci" }, "in CI"],
    ["review", { column: "building", stage: "review" }, "in review"],
    ["merge", { column: "building", stage: "merge" }, "in merge"],
    ["building without a stage", { column: "building" }, "building"],
    ["queued", { column: "queued", place: 3 }, "queued #3"],
    ["queued without a place", { column: "queued" }, "queued"],
    ["shaping", { column: "shaping" }, "shaping"],
    ["needs you", { column: "needs-you" }, "needs you"],
    ["later", { column: "later" }, "later"],
    ["done", { column: "done" }, "done"],
    ["missing", null, ""],
  ];
  for (const [name, fields, expected] of cases) {
    await t.test(name, () => {
      const beads = new Map(deps);
      if (fields) beads.set(missing.id, bead(missing.id, fields));
      assert.equal(depState(missing, beads), expected);
    });
  }
});

test("waitsOnText names the first blocker and counts the rest", () => {
  assert.deepEqual(waitsOnText(undefined, deps), { lead: "", more: 0 });
  assert.deepEqual(waitsOnText([], deps), { lead: "", more: 0 });
  assert.deepEqual(waitsOnText([schema], deps), { lead: "Waits on Schema · in review", more: 0 });
  assert.deepEqual(waitsOnText([schema, auth, missing], deps), { lead: "Waits on Schema · in review", more: 2 });
  assert.deepEqual(waitsOnText([missing, schema], deps), { lead: "Waits on API", more: 1 });
  assert.deepEqual(waitsOnText([{ id: "x", title: "" }], undefined), { lead: "Waits on x", more: 0 });
});

test("waitSentence describes one or several blockers and omits missing states", () => {
  assert.equal(waitSentence(undefined, deps), "");
  assert.equal(waitSentence([], deps), "");
  assert.equal(waitSentence([schema], deps), "Starts once 1 bead merges: Schema (in review)");
  assert.equal(
    waitSentence([schema, auth, missing], deps),
    "Starts once 3 beads merge: Schema (in review), Auth fix (queued #3), API",
  );
});

test("compareBeads puts what needs the lead first, then priority, then title", () => {
  const items = [
    bead("quiet-p1", { priority: 1 }),
    bead("act", { needs: true, tone: "act", priority: 3 }),
    bead("alarm", { needs: true, tone: "alarm", priority: 4 }),
    bead("quiet-p0", { priority: 0 }),
    bead("ask", { needs: true, tone: "ask" }),
  ];
  assert.deepEqual(
    items.sort(compareBeads).map((b) => b.id),
    ["alarm", "ask", "act", "quiet-p0", "quiet-p1"],
  );
});

test("stageIndex and compareBuilding order by stage closest to merge, then compareBeads", () => {
  assert.equal(stageIndex(undefined), -1);
  assert.equal(stageIndex("build"), 0);
  assert.equal(stageIndex("ci"), 1);
  assert.equal(stageIndex("review"), 2);
  assert.equal(stageIndex("merge"), 3);

  const items = [
    bead("b-build-p0", { column: "building", stage: "build", priority: 0 }),
    bead("b-ci", { column: "building", stage: "ci", priority: 3 }),
    bead("b-merge", { column: "building", stage: "merge", priority: 4 }),
    bead("b-review-p2", { column: "building", stage: "review", priority: 2 }),
    bead("b-review-p1", { column: "building", stage: "review", priority: 1 }),
  ];
  assert.deepEqual(
    items.sort(compareBuilding).map((b) => b.id),
    ["b-merge", "b-review-p1", "b-review-p2", "b-ci", "b-build-p0"],
  );
});

test("compareQueued orders by API place, then compareBeads", () => {
  const items = [
    bead("q-3", { column: "queued", place: 3, priority: 0 }),
    bead("q-unplaced", { column: "queued", priority: 0 }),
    bead("q-1", { column: "queued", place: 1, priority: 4 }),
    bead("q-2-b", { column: "queued", place: 2, priority: 2 }),
    bead("q-2-a", { column: "queued", place: 2, priority: 1 }),
  ];
  assert.deepEqual(
    items.sort(compareQueued).map((b) => b.id),
    ["q-1", "q-2-a", "q-2-b", "q-3", "q-unplaced"],
  );
});

test("relationOf labels prerequisites and dependents within the same repo", () => {
  const active = {
    repo: "app",
    bead: bead("mid", {
      waitsOn: [{ id: "pre", title: "Pre" }],
      unlocks: [{ id: "post", title: "Post" }],
    }),
  };
  assert.equal(relationOf({ repo: "app", id: "mid" }, null), "");
  assert.equal(relationOf({ repo: "app", id: "mid" }, active), "");
  const prerequisite = relationOf({ repo: "app", id: "pre" }, active);
  const dependent = relationOf({ repo: "app", id: "post" }, active);
  assert.equal(prerequisite && relationLabels[prerequisite], "Needed first");
  assert.equal(dependent && relationLabels[dependent], "Waits on it");
  assert.equal(relationOf({ repo: "app", id: "other" }, active), "");
  assert.equal(relationOf({ repo: "other-repo", id: "pre" }, active), "");
});

test("orderLater puts stale beads first, oldest updated first", () => {
  const items = [
    { repo: "app", bead: bead("fresh-1", { owner: "later", updated: "2026-12-07T10:00:00Z" }) },
    { repo: "app", bead: bead("stale-newer", { owner: "later", staleLater: true, updated: "2026-11-20T10:00:00Z" }) },
    { repo: "app", bead: bead("fresh-2", { owner: "later", updated: "2026-12-01T10:00:00Z" }) },
    { repo: "app", bead: bead("stale-older", { owner: "later", staleLater: true, updated: "2026-11-10T10:00:00Z" }) },
  ];
  const { stale, ordered } = orderLater(items);
  assert.deepEqual(
    stale.map((it) => it.bead.id),
    ["stale-older", "stale-newer"],
  );
  assert.deepEqual(
    ordered.map((it) => it.bead.id),
    ["stale-older", "stale-newer", "fresh-1", "fresh-2"],
  );
});

test("stripCounts counts each pipeline state and ignores needs-you and unknown columns", () => {
  assert.deepEqual(stripCounts([]), { shaping: 0, queued: 0, building: 0, done: 0, later: 0 });
  const beads = [
    bead("n1", { column: "needs-you" }),
    bead("s1", { column: "shaping" }),
    bead("s2", { column: "shaping" }),
    bead("q1", { column: "queued" }),
    bead("b1", { column: "building" }),
    bead("b2", { column: "building" }),
    bead("b3", { column: "building" }),
    bead("d1", { column: "done" }),
    bead("d2", { column: "done" }),
    bead("l1", { column: "later" }),
    bead("x1", { column: "" }),
  ];
  assert.deepEqual(stripCounts(beads), { shaping: 2, queued: 1, building: 3, done: 2, later: 1 });
});

test("groupShaping folds beads waiting on the same open bead and keeps unblocked and sole waiters separate", () => {
  const lint = { id: "b-lint", title: "Turn on gocognit" };
  const api = { id: "b-api", title: "Board API" };
  const solo = { id: "b-solo", title: "One-off blocker" };
  const items = [
    { repo: "app", bead: bead("u-p2", { column: "shaping", priority: 2 }) },
    { repo: "app", bead: bead("u-p1", { column: "shaping", priority: 1 }) },
    { repo: "app", bead: bead("solo-waiter", { column: "shaping", priority: 0, waitsOn: [solo] }) },
    { repo: "app", bead: bead("lint-2", { column: "shaping", priority: 3, waitsOn: [lint] }) },
    { repo: "app", bead: bead("lint-1", { column: "shaping", priority: 1, waitsOn: [lint, api] }) },
    { repo: "app", bead: bead("lint-3", { column: "shaping", priority: 2, waitsOn: [lint] }) },
    { repo: "app", bead: bead("api-1", { column: "shaping", priority: 2, waitsOn: [api] }) },
    { repo: "app", bead: bead("api-2", { column: "shaping", priority: 1, waitsOn: [api] }) },
    // Same blocker id in a different repo stays in its own repo and is not merged with app/b-lint.
    { repo: "other", bead: bead("other-lint", { column: "shaping", priority: 1, waitsOn: [lint] }) },
  ];

  const got = groupShaping(items);
  assert.deepEqual(
    got.beads.map((it) => it.bead.id),
    ["u-p1", "u-p2", "solo-waiter", "other-lint"],
  );
  assert.deepEqual(
    got.groups.map((g) => ({ key: g.key, blocker: g.blocker.title, ids: g.items.map((it) => it.bead.id) })),
    [
      { key: "app/b-lint", blocker: "Turn on gocognit", ids: ["lint-1", "lint-3", "lint-2"] },
      { key: "app/b-api", blocker: "Board API", ids: ["api-2", "api-1"] },
    ],
  );
});

test("groupShaping folds a bead under the blocker most beads wait on, not the first listed", () => {
  const a = { id: "b-a", title: "A" };
  const b = { id: "b-b", title: "B" };
  const got = groupShaping([
    { repo: "app", bead: bead("ab", { column: "shaping", priority: 1, waitsOn: [a, b] }) },
    { repo: "app", bead: bead("b", { column: "shaping", priority: 2, waitsOn: [b] }) },
    // A bead in another repo waiting on B does not count towards app/b-b.
    { repo: "other", bead: bead("other-b", { column: "shaping", priority: 1, waitsOn: [b] }) },
  ]);
  assert.deepEqual(
    got.groups.map((g) => ({ key: g.key, ids: g.items.map((it) => it.bead.id) })),
    [{ key: "app/b-b", ids: ["ab", "b"] }],
  );
  assert.deepEqual(
    got.beads.map((it) => it.bead.id),
    ["other-b"],
  );
});

test("waitGroupRelation labels a group for its blocker and its members", () => {
  const blocker = { id: "b-lint", title: "Turn on gocognit" };
  const { groups } = groupShaping([
    { repo: "app", bead: bead("w1", { column: "shaping", waitsOn: [blocker] }) },
    { repo: "app", bead: bead("w2", { column: "shaping", waitsOn: [blocker] }) },
  ]);
  const g = groups[0];
  const activeBlocker = { repo: "app", bead: bead(blocker.id, { column: "building" }) };
  const unrelated = {
    repo: "app",
    bead: bead("other", { unlocks: [{ id: "x", title: "x" }] }),
  };
  assert.equal(waitGroupRelation(g, null), "");
  assert.equal(waitGroupRelation(g, activeBlocker), "unlocks");
  assert.equal(waitGroupRelation(g, g.items[0]), "waits");
  assert.equal(waitGroupRelation(g, { ...g.items[0], repo: "other" }), "");
  assert.equal(waitGroupRelation(g, unrelated), "");
  assert.equal(waitGroupRelation(g, {
    repo: "app",
    bead: bead("outside", { waitsOn: [{ id: "w2", title: "w2" }] }),
  }), "waits");
});

test("nextToLand names the next bead to merge, else the next to start, else null", () => {
  const bBuild = { repo: "app", bead: bead("b1", { column: "building", stage: "build" }) };
  const bReview = { repo: "app", bead: bead("b2", { column: "building", stage: "review" }) };
  const qSecond = { repo: "app", bead: bead("q2", { column: "queued", place: 2 }) };
  const qFirst = { repo: "app", bead: bead("q1", { column: "queued", place: 1 }) };

  assert.deepEqual(nextToLand([bBuild, bReview], [qSecond, qFirst]), { kind: "merge", item: bReview });
  assert.deepEqual(nextToLand([], [qSecond, qFirst]), { kind: "start", item: qFirst });
  assert.equal(nextToLand([], []), null);
});

test("selectedGoals shows the selected repo's goals and hides them when All covers several repos", () => {
  const repos: RepoBeads[] = [
    { name: "alpha", goals: [{ id: "fast", goal: "Fast." }, { id: "safe", goal: "Safe." }], beads: [] },
    { name: "beta", goals: [{ id: "clean", goal: "Clean." }], beads: [] },
  ];
  assert.deepEqual(selectedGoals([repos[0]], "all"), repos[0].goals);
  assert.deepEqual(selectedGoals(repos, "all"), []);
  assert.deepEqual(selectedGoals(repos, "beta"), repos[1].goals);
  assert.deepEqual(selectedGoals([], "all"), []);
});

test("chainOf walks a bead's waits upstream and its direct unlocks", async (t) => {
  const ref = (id: string) => ({ id, title: id.toUpperCase() });
  const on = (id: string, waits: string[], unlocks: string[] = [], over: Partial<Bead> = {}) =>
    bead(id, { title: id.toUpperCase(), column: "shaping", waitsOn: waits.map(ref), unlocks: unlocks.map(ref), ...over });
  const board = (...list: Bead[]) => new Map(list.map((b) => [b.id, b]));
  const ids = (steps: { id: string }[]) => steps.map((s) => s.id);

  await t.test("straight chain", () => {
    const beads = board(on("a", [], ["b"], { column: "building", stage: "ci" }), on("b", ["a"], ["c"]), on("c", ["b"], ["d"]), on("d", ["c"]));
    const chain = chainOf(beads.get("c")!, beads)!;
    assert.deepEqual(chain.up, [
      { id: "a", title: "A", state: "in CI" },
      { id: "b", title: "B", state: "shaping" },
    ]);
    assert.deepEqual(chain.self, { id: "c", title: "C", state: "shaping" });
    assert.deepEqual(chain.down, [{ id: "d", title: "D", state: "shaping" }]);
  });

  await t.test("the links given win over the board's copy of the bead", () => {
    const beads = board(on("a", [], ["b"]), on("b", ["a"]), on("c", []));
    assert.equal(chainOf({ id: "b", title: "B" }, beads), null);
    const chain = chainOf(on("b", ["c"]), beads)!;
    assert.deepEqual(ids(chain.up), ["c"]);
    assert.deepEqual(chain.self, { id: "b", title: "B", state: "shaping" });
  });

  await t.test("diamond lists each bead once, each after what it waits on", () => {
    const beads = board(on("a", []), on("b", ["a"]), on("c", ["a", "b"]), on("d", ["b", "c"]));
    assert.deepEqual(ids(chainOf(beads.get("d")!, beads)!.up), ["a", "b", "c"]);
  });

  await t.test("cycle ends the walk", () => {
    const beads = board(on("a", ["c"], ["b"]), on("b", ["a"], ["c"]), on("c", ["b"], ["a"]));
    const chain = chainOf(beads.get("c")!, beads)!;
    assert.deepEqual(ids(chain.up), ["a", "b"]);
    assert.deepEqual(chain.down, []);
  });

  await t.test("a bead not on the board shows by its title without state", () => {
    const beads = board(on("b", ["x"]), on("c", ["b"]));
    assert.deepEqual(chainOf(beads.get("c")!, beads)!.up, [
      { id: "x", title: "X", state: "" },
      { id: "b", title: "B", state: "shaping" },
    ]);
    assert.deepEqual(chainOf(on("c", ["b"]), undefined)!.up, [{ id: "b", title: "B", state: "" }]);
  });

  await t.test("no waits and no unlocks has no chain", () => {
    assert.equal(chainOf(on("a", []), board(on("a", []))), null);
  });
});

test("foldChain folds the middle of a long chain but keeps the given step", async (t) => {
  const steps = Array.from({ length: 12 }, (_, i) => i);
  const shown = (f: ReturnType<typeof foldChain<number>>) => f.map((x) => ("step" in x ? x.step : `+${x.more.length}`));

  await t.test("eight steps or fewer show whole", () => {
    assert.deepEqual(shown(foldChain(steps.slice(0, 8), 4)), [0, 1, 2, 3, 4, 5, 6, 7]);
  });
  await t.test("kept step at an end leaves one fold", () => {
    assert.deepEqual(shown(foldChain(steps, 11)), [0, 1, 2, "+6", 9, 10, 11]);
  });
  await t.test("kept step in the middle splits the fold", () => {
    assert.deepEqual(shown(foldChain(steps, 5)), [0, 1, 2, "+2", 5, "+3", 9, 10, 11]);
  });
  await t.test("the folds hold the hidden steps", () => {
    assert.deepEqual(foldChain(steps, 0)[3], { more: [3, 4, 5, 6, 7, 8] });
  });
});
