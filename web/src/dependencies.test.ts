import assert from "node:assert/strict";
import { test } from "node:test";
import type { Bead } from "./api.ts";
import { dependencies, diagram, matchingGroups, nodeHeight, nodeWidth, workStatus } from "./dependencies.ts";

const ref = (id: string) => ({ id, title: `Title ${id}` });
function bead(id: string, waits: string[] = [], unlocks: string[] = []): Bead {
  return {
    ...ref(id), column: "queued", priority: 2, type: "task", updated: "",
    waitsOn: waits.map(ref), unlocks: unlocks.map(ref),
  };
}

test("a fork and join share one root, without adding an edge between siblings", () => {
  const { groups, nodes } = dependencies([
    bead("end", ["left", "right"]),
    bead("left", ["start"], ["end"]),
    bead("right", ["start"], ["end"]),
    bead("start", [], ["left", "right"]),
    bead("unrelated"),
  ]);
  assert.equal(groups.length, 1);
  assert.equal(groups[0].waiting, 3);
  assert.equal(nodes.size, 4);
  const { points, edges } = diagram(groups[0])!;
  const byID = new Map(points.map((p) => [p.node.id, p]));
  const left = byID.get("left")!;
  const right = byID.get("right")!;
  assert.equal(left.x, right.x);
  assert.ok(Math.abs(left.y - right.y) > nodeHeight);
  assert.ok(byID.get("start")!.x + nodeWidth < left.x);
  assert.ok(byID.get("end")!.x > right.x + nodeWidth);
  assert.deepEqual(edges.map((e) => [e.from, e.to]).sort(), [
    ["left", "end"], ["right", "end"], ["start", "left"], ["start", "right"],
  ]);
});

test("references at either end stay visible even when the board omits the bead", () => {
  const { nodes, groups } = dependencies([bead("here", ["prior", "prior"], ["next"])]);
  assert.equal(nodes.size, 3);
  assert.equal(groups[0].waiting, 2);
  assert.equal(nodes.get("prior")!.bead, undefined);
  assert.equal(nodes.get("prior")!.title, "Title prior");
  assert.deepEqual([...nodes.get("prior")!.unlocks], ["here"]);
  assert.deepEqual([...nodes.get("next")!.waits], ["here"]);
  assert.equal(diagram(groups[0])!.edges.length, 2);
});

test("a match anywhere in a group keeps the entire group and no others", () => {
  const { groups } = dependencies([
    { ...bead("start", [], ["end"]), pr: "https://github.com/x/y/pull/42" },
    bead("other", ["prior"]),
  ]);
  assert.equal(groups.length, 2);
  assert.equal(matchingGroups(groups, "  "), groups);
  for (const search of ["#42", "end", "TITLE START"]) {
    assert.deepEqual(matchingGroups(groups, search), [groups[0]]);
  }
  assert.deepEqual(matchingGroups(groups, "absent"), []);
});

test("a cycle falls back to the real relationships without breaking independent groups", () => {
  const { groups } = dependencies([bead("x", ["y"]), bead("y", ["x", "z"]), bead("normal", ["first"])]);
  assert.equal(diagram(groups[0]), null);
  assert.equal(groups[0].waiting, 2);
  assert.ok(diagram(groups[1]));
});

test("a redundant direct edge routes above the middle column", () => {
  const { groups } = dependencies([bead("b", ["a"]), bead("c", ["a", "b"])]);
  const { edges, points, height } = diagram(groups[0])!;
  assert.equal(edges.length, 3);
  assert.ok(points.every((p) => p.y > 0 && p.y + nodeHeight <= height));
  assert.ok(edges.every((e) => !e.path.includes("NaN")));
});

test("large groups keep the common blocker and destination near the first row", () => {
  const siblings = Array.from({ length: 12 }, (_, i) => bead(`job-${i}`, ["start"]));
  const { groups } = dependencies([...siblings, bead("end", siblings.map((b) => b.id))]);
  const { edges, points } = diagram(groups[0])!;
  assert.equal(edges.length, 24);
  for (const id of ["start", "end"]) {
    assert.ok(points.find((p) => p.node.id === id)!.y < 2 * nodeHeight);
  }
  assert.equal(new Set(edges.filter((e) => e.to === "end").map((e) => e.arrow)).size, 1);
});

test("work status uses the dispatcher’s signal and never guesses a merge or queue position", () => {
  assert.equal(workStatus().text, "Off board");
  assert.equal(workStatus({ ...bead("x"), place: 2 }).text, "Queued #2");
  assert.equal(workStatus(bead("x", ["y"])).text, "Queued");
  assert.equal(workStatus({ ...bead("x"), column: "building", atMerge: true, signal: "Merging" }).text, "Awaiting merge update");
  assert.equal(workStatus({ ...bead("x"), column: "building", signal: "In review" }).text, "In review");
  assert.equal(workStatus({ ...bead("x"), needs: true, signal: "Answer needed" }).tone, "attention");
});
