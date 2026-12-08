import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, RepoBeads } from "./api.ts";
import { compareRank, nextKey, relationOf, waitsOnText } from "./graph.ts";

const bead = (id: string, over: Partial<Bead> = {}): Bead => ({
  id,
  title: id,
  type: "task",
  priority: 2,
  column: "backlog",
  updated: "2026-12-08T10:00:00Z",
  ...over,
});

test("waitsOnText", () => {
  assert.deepEqual(waitsOnText(undefined), { lead: "", more: 0 });
  assert.deepEqual(waitsOnText([]), { lead: "", more: 0 });
  assert.deepEqual(waitsOnText([{ id: "a", title: "Schema" }]), { lead: "Waits on Schema", more: 0 });
  assert.deepEqual(
    waitsOnText([
      { id: "a", title: "Schema" },
      { id: "b", title: "API" },
      { id: "c", title: "Auth" },
    ]),
    { lead: "Waits on Schema", more: 2 },
  );
  assert.deepEqual(waitsOnText([{ id: "a", title: "" }]), { lead: "Waits on a", more: 0 });
});

test("compareRank orders by server rank with unranked last", () => {
  assert.equal(compareRank(bead("a"), bead("b")), 0);
  assert.ok(compareRank(bead("a", { rank: 1 }), bead("b", { rank: 3 })) < 0);
  assert.ok(compareRank(bead("a", { rank: 3 }), bead("b", { rank: 1 })) > 0);
  assert.ok(compareRank(bead("a", { rank: 2 }), bead("b")) < 0);
  assert.ok(compareRank(bead("a"), bead("b", { rank: 2 })) > 0);
});

test("nextKey picks the lowest-ranked selectable backlog bead or none", () => {
  const col = (_r: string, b: Bead) => b.column;
  assert.equal(nextKey([{ name: "app", beads: [bead("a"), bead("b", { column: "selected", selectable: true, rank: 1 })] }], col), "");

  const repos: RepoBeads[] = [
    { name: "a", beads: [bead("x", { selectable: true, rank: 2 }), bead("z", { selectable: true, rank: 4 })] },
    { name: "b", beads: [bead("y", { selectable: true, rank: 1, next: true }), bead("w", { selectable: true, rank: 3 })] },
  ];
  assert.equal(nextKey(repos, col), "b/y");
  // When the top one is optimistically moving to selected, the next rank wins.
  assert.equal(
    nextKey(repos, (_r, b) => (b.id === "y" ? "selected" : b.column)),
    "a/x",
  );
  // Filtered to one repo, the subset preserves the server's order.
  assert.equal(nextKey([repos[0]], col), "a/x");
});

test("relationOf highlights waitsOn and unlocks and dims others", () => {
  const active = {
    repo: "app",
    bead: bead("mid", {
      waitsOn: [{ id: "pre", title: "Pre" }],
      unlocks: [{ id: "post", title: "Post" }],
    }),
  };
  assert.equal(relationOf({ repo: "app", id: "mid" }, null), "");
  assert.equal(relationOf({ repo: "app", id: "mid" }, { repo: "app", bead: bead("solo") }), "");
  assert.equal(relationOf({ repo: "app", id: "mid" }, active), "focus");
  assert.equal(relationOf({ repo: "app", id: "pre" }, active), "waits");
  assert.equal(relationOf({ repo: "app", id: "post" }, active), "unlocks");
  assert.equal(relationOf({ repo: "app", id: "other" }, active), "dim");
  // Same id in another repo is dimmed, never linked across repos.
  assert.equal(relationOf({ repo: "other-repo", id: "pre" }, active), "dim");
});
