import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead } from "./api.ts";
import { compareBeads, orderLater, relationOf, waitsOnText } from "./graph.ts";

const bead = (id: string, over: Partial<Bead> = {}): Bead => ({
  id,
  title: id,
  type: "task",
  priority: 2,
  column: "later",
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

test("orderLater puts stale beads first, oldest updated first", () => {
  const items = [
    { repo: "app", bead: bead("fresh-1", { owner: "parked", updated: "2026-12-07T10:00:00Z" }) },
    { repo: "app", bead: bead("stale-newer", { owner: "parked", staleParked: true, updated: "2026-11-20T10:00:00Z" }) },
    { repo: "app", bead: bead("fresh-2", { owner: "parked", updated: "2026-12-01T10:00:00Z" }) },
    { repo: "app", bead: bead("stale-older", { owner: "parked", staleParked: true, updated: "2026-11-10T10:00:00Z" }) },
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
