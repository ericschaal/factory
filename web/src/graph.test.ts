import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, RepoBeads } from "./api.ts";
import { nextKey, relationOf, waitsOnText } from "./graph.ts";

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

test("nextKey picks one selectable backlog bead or none", () => {
  const col = (_r: string, b: Bead) => b.column;
  assert.equal(nextKey([{ name: "app", beads: [bead("a"), bead("b", { column: "selected", selectable: true })] }], col), "");

  const repos: RepoBeads[] = [
    {
      name: "app",
      beads: [
        bead("second", { selectable: true, rank: 2, priority: 2 }),
        bead("first", { selectable: true, rank: 1, next: true, priority: 2 }),
      ],
    },
  ];
  assert.equal(nextKey(repos, col), "app/first");
  // When the top one is optimistically moving to selected, the next rank wins.
  assert.equal(
    nextKey(repos, (_r, b) => (b.id === "first" ? "selected" : b.column)),
    "app/second",
  );

  // Across multiple repos, still picks exactly one.
  const multi: RepoBeads[] = [
    { name: "a", beads: [bead("x", { selectable: true, rank: 1, next: true, priority: 2, created: "2026-12-08T08:00:00Z" })] },
    { name: "b", beads: [bead("y", { selectable: true, rank: 1, next: true, priority: 1, created: "2026-12-08T09:00:00Z" })] },
  ];
  assert.equal(nextKey(multi, col), "b/y");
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
