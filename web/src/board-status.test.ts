import { test } from "node:test";
import assert from "node:assert/strict";
import { boardTitle, connectionLabel, outdated } from "./board-status.ts";

test("the title shows the Needs you count when positive", () => {
  assert.equal(boardTitle(0), "Factory board");
  assert.equal(boardTitle(3), "(3) Factory board");
});

test("the connection label distinguishes initial and later connection attempts", () => {
  assert.equal(connectionLabel(false, false), "Connecting…");
  assert.equal(connectionLabel(true, true), "Live");
  assert.equal(connectionLabel(false, true), "Reconnecting…");
});

test("outdated", async (t) => {
  const cases: [string, number, number, boolean][] = [
    ["an earlier publication", 6, 7, true],
    ["a later publication", 8, 7, false],
    ["the same publication", 7, 7, false],
  ];
  for (const [name, revision, shown, want] of cases) {
    await t.test(name, () => assert.equal(outdated({ revision }, { revision: shown }), want));
  }
});

// The goals' response arrives first, and the beads' response of the same
// version after it: the board keeps the goals.
test("a version's responses arriving out of order keep its goals", () => {
  const beads = { revision: 2, version: 7, settled: false, goals: ["old"] };
  const goals = { revision: 3, version: 7, settled: true, goals: ["new"] };
  let view = { revision: 1, version: 6, settled: true, goals: ["old"] };
  for (const v of [goals, beads]) if (!outdated(v, view)) view = v;
  assert.deepEqual(view, goals);
});
