import { test, type TestContext } from "node:test";
import assert from "node:assert/strict";
import type { Bead } from "./api.ts";
import { chainOf } from "./graph.ts";
import "./dom.ts";

const { flushSync, mount, tick, unmount } = await import("svelte");
const { default: Chain } = await import("./Chain.svelte");

const ref = (id: string) => ({ id, title: id.toUpperCase() });
const bead = (id: string, waits: string[] = [], unlocks: string[] = []): Bead => ({
  ...ref(id), type: "task", priority: 2, updated: "", column: "shaping",
  waitsOn: waits.map(ref), unlocks: unlocks.map(ref),
});

function mountChain(t: TestContext, self: Bead, others: Bead[] = []) {
  const target = document.createElement("div");
  document.body.append(target);
  const opened: string[] = [];
  const beads = new Map(others.map((b) => [b.id, b]));
  const chain = chainOf(self, beads)!;
  const props = { chain, beads, waitsOn: self.waitsOn, onopen: (id: string) => opened.push(id) };
  const c = mount(Chain, { target, props });
  t.after(() => { void unmount(c); target.remove(); });
  flushSync();
  const ids = (name: string) => Array.from(target.querySelectorAll<HTMLButtonElement>(`[aria-label="${name}"] button`)).map((el) => el.dataset.id);
  return { target, opened, ids };
}

test("parallel prerequisites, shared earlier work and direct dependents stay distinct", (t) => {
  const { target, opened, ids } = mountChain(t, bead("c", ["a", "b"], ["d"]), [
    { ...bead("a", ["first"]), signal: "In CI", column: "building" },
    bead("b", ["first"]), bead("d", ["c", "extra"]),
  ]);
  assert.deepEqual(ids("Waits on"), ["a", "b"]);
  assert.deepEqual(ids("Earlier prerequisites"), ["first"]);
  assert.deepEqual(ids("Unlocks"), ["d"]);
  assert.equal(target.querySelectorAll('[data-id="first"]').length, 1);
  assert.match(target.querySelector('[data-id="a"]')!.textContent!, /In CI/);
  const child = target.querySelector<HTMLButtonElement>('[data-id="d"]')!;
  assert.match(child.textContent!, /Waits on 1 more/);
  child.click();
  assert.deepEqual(opened, ["d"]);
});

test("expanding a long list focuses the first hidden prerequisite", async (t) => {
  const all = [..."abcdefghi"];
  const { target, ids } = mountChain(t, bead("z", all));
  assert.deepEqual(ids("Waits on"), all.slice(0, 4));
  const more = target.querySelector<HTMLButtonElement>("button.more")!;
  assert.match(more.textContent!, /Show 5 more/);
  more.focus();
  more.click();
  await tick();
  assert.deepEqual(ids("Waits on"), all);
  assert.equal(target.querySelector("button.more"), null);
  assert.equal((document.activeElement as HTMLElement | null)?.dataset.id, "e");
});
