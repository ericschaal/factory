import { test } from "node:test";
import assert from "node:assert/strict";
import { answeredMany, clear, dismiss, inFlight, label, markKey, shown, step, type Act, type Mark, type Marks, type Step } from "./pending.ts";

const k = markKey("factory", "b-1");
const other = markKey("factory", "b-2");
const reads = (version: number) => new Map([["factory", version]]);

test("inFlight", async (t) => {
  const cases: [string, Mark | undefined, Act | null][] = [
    ["move out", { act: "approve" }, "approve"],
    ["refused", { refused: "it changed" }, null],
    ["answered", { act: "approve", version: 0 }, null],
    ["no mark", undefined, null],
  ];
  for (const [name, mark, want] of cases) {
    await t.test(name, () => assert.equal(inFlight(mark), want));
  }
});

test("step", async (t) => {
  const cases: [string, Marks, Step, number, Marks][] = [
    ["start marks the bead at once", {}, { act: "approve" }, 5, { [k]: { act: "approve" } }],
    ["start replaces a refusal", { [k]: { refused: "no" } }, { act: "queue" }, 5, { [k]: { act: "queue" } }],
    ["answered keeps the move until the board shows it", { [k]: { act: "approve" } }, { answer: { version: 7, message: "ok" } }, 5, { [k]: { act: "approve", version: 7 } }],
    ["answered, the shown board already shows it", { [k]: { act: "approve" } }, { answer: { version: 7 } }, 7, {}],
    ["answered without a version", { [k]: { act: "approve" } }, { answer: { message: "ok" } }, 5, {}],
    ["refused", { [k]: { act: "approve" } }, { answer: { version: 9, error: "it changed", stale: true } }, 5, { [k]: { refused: "it changed" } }],
    ["failed", { [k]: { act: "drop" } }, { failed: "TypeError: Failed to fetch" }, 5, { [k]: { refused: "TypeError: Failed to fetch" } }],
    ["answer with no move out", {}, { answer: { version: 7 } }, 5, {}],
    ["answer to a move already answered", { [k]: { act: "approve", version: 7 } }, { answer: { error: "late" } }, 5, { [k]: { act: "approve", version: 7 } }],
    ["other beads are untouched", { [other]: { act: "drop" } }, { act: "later" }, 5, { [other]: { act: "drop" }, [k]: { act: "later" } }],
  ];
  for (const [name, marks, s, at, want] of cases) {
    await t.test(name, () => assert.deepEqual(step(marks, k, s, reads(at)), want));
  }
});

test("shown", async (t) => {
  const marks: Marks = { [k]: { act: "approve", version: 7 }, [other]: { act: "drop" } };
  const cases: [string, number, Marks][] = [
    ["a lower version keeps it", 6, marks],
    ["the move's version clears it", 7, { [other]: { act: "drop" } }],
    ["a higher version clears it", 8, { [other]: { act: "drop" } }],
  ];
  for (const [name, version, want] of cases) {
    await t.test(name, () => assert.deepEqual(shown(marks, reads(version)), want));
  }
  await t.test("a move still out stays", () => assert.deepEqual(shown({ [k]: { act: "send" } }, reads(100)), { [k]: { act: "send" } }));
  await t.test("a refusal stays", () => assert.deepEqual(shown({ [k]: { refused: "no" } }, reads(100)), { [k]: { refused: "no" } }));
});

test("dismiss and clear", async (t) => {
  await t.test("dismiss drops a refusal", () => assert.deepEqual(dismiss({ [k]: { refused: "no" } }, k), {}));
  await t.test("dismiss keeps a move", () => assert.deepEqual(dismiss({ [k]: { act: "send" } }, k), { [k]: { act: "send" } }));
  await t.test("clear drops a move", () => assert.deepEqual(clear({ [k]: { act: "drop" }, [other]: { act: "drop" } }, k), { [other]: { act: "drop" } }));
});

test("label", async (t) => {
  const cases: [string, Parameters<typeof label>[0], ReturnType<typeof label>][] = [
    ["going", { act: "approve" }, { text: "Approving…", state: "going" }],
    ["done", { act: "approve", version: 3 }, { text: "Approved", state: "done" }],
    ["setting aside", { act: "later" }, { text: "Setting aside…", state: "going" }],
    ["taken back", { act: "takeBack", version: 1 }, { text: "Taken back", state: "done" }],
    ["refused", { refused: "it changed" }, { text: "it changed", state: "refused" }],
  ];
  for (const [name, m, want] of cases) {
    await t.test(name, () => assert.deepEqual(label(m), want));
  }
});

test("answeredMany", async (t) => {
  const refs = [{ repo: "factory", id: "b-1" }, { repo: "factory", id: "b-2" }];
  const out: Marks = { [k]: { act: "drop" }, [other]: { act: "drop" } };
  const cases: [string, Parameters<typeof answeredMany>[2], boolean, Marks][] = [
    ["all dropped", { version: 7, dropped: ["b-1", "b-2"] }, false, { [k]: { act: "drop", version: 7 }, [other]: { act: "drop", version: 7 } }],
    ["one skipped as stale", { version: 7, dropped: ["b-1"], skipped: ["b-2"], stale: true }, false, { [k]: { act: "drop", version: 7 } }],
    ["one failed", { version: 7, dropped: ["b-2"], failed: ["b-1 (boom)"] }, false, { [other]: { act: "drop", version: 7 } }],
    ["many repos name beads by repo/id", { version: 7, dropped: ["factory/b-1"] }, true, { [k]: { act: "drop", version: 7 } }],
    ["one repo does not match repo/id", { version: 7, dropped: ["factory/b-1"] }, false, {}],
    ["an error clears them all", { version: 7, error: "none dropped", skipped: ["b-1", "b-2"] }, false, {}],
  ];
  for (const [name, r, many, want] of cases) {
    await t.test(name, () => assert.deepEqual(answeredMany(out, refs, r, many, reads(5)), want));
  }
});

test("only a successful read of the bead's repo clears its mark", () => {
  const healthy = markKey("org/healthy", "b-1");
  const refs = [{ repo: "factory", id: "b-1" }, { repo: "org/healthy", id: "b-1" }];
  const going: Marks = { [k]: { act: "drop" }, [healthy]: { act: "drop" } };
  const answered: Marks = { [k]: { act: "drop", version: 7 }, [healthy]: { act: "drop", version: 7 } };
  const readVersions = new Map([["factory", 6], ["org/healthy", 7]]);
  const kept = { [k]: answered[k] };

  assert.deepEqual(shown(answered, readVersions), kept);
  assert.deepEqual(answeredMany(going, refs, { version: 7, dropped: [k, healthy] }, true, readVersions), kept);
  assert.deepEqual(shown(kept, new Map([["factory", 8], ["org/healthy", 8]])), {});
});

test("a partial board keeps a move answered before its repo finishes reading", () => {
  const view = { version: 8, repos: [{ name: "factory", read: 6 }, { name: "fast", read: 8 }] };
  const versions = () => new Map(view.repos.map(r => [r.name, r.read]));
  const marks = step({ [k]: { act: "approve" } }, k, { answer: { version: 7 } }, versions());
  assert.deepEqual(shown(marks, versions()), { [k]: { act: "approve", version: 7 } });
  view.repos[0].read = view.version;
  assert.deepEqual(shown(marks, versions()), {});
});
