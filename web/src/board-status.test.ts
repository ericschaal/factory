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
  const cases: [string, [number, boolean], [number, boolean], boolean][] = [
    ["a lower version", [6, true], [7, false], true],
    ["a higher version", [8, false], [7, true], false],
    ["the beads of a version whose goals are shown", [7, false], [7, true], true],
    ["the goals of a version whose beads are shown", [7, true], [7, false], false],
    ["the same board again", [7, true], [7, true], false],
    ["the same beads again", [7, false], [7, false], false],
  ];
  for (const [name, [version, settled], [shownVersion, shownSettled], want] of cases) {
    await t.test(name, () => assert.equal(outdated({ version, settled }, { version: shownVersion, settled: shownSettled }), want));
  }
});

// The goals' response arrives first, and the beads' response of the same
// version after it: the board keeps the goals.
test("a version's responses arriving out of order keep its goals", () => {
  const beads = { version: 7, settled: false, goals: ["old"] };
  const goals = { version: 7, settled: true, goals: ["new"] };
  let view = { version: 6, settled: true, goals: ["old"] };
  for (const v of [goals, beads]) if (!outdated(v, view)) view = v;
  assert.deepEqual(view, goals);
});
