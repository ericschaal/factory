import { test } from "node:test";
import assert from "node:assert/strict";
import type { Chain as ChainSteps } from "./graph.ts";
import "./dom.ts";

const { flushSync, mount, tick, unmount } = await import("svelte");
const { default: Chain } = await import("./Chain.svelte");

const step = (id: string, state = "") => ({ id, title: id.toUpperCase(), state });

function mountChain(t: { after: (fn: () => void) => void }, chain: ChainSteps, opened: string[] = []) {
  const target = document.createElement("div");
  document.body.append(target);
  const c = mount(Chain, { target, props: { chain, onopen: (id: string) => opened.push(id) } });
  t.after(() => { void unmount(c); target.remove(); });
  flushSync();
  return target;
}

const rows = (el: Element) =>
  Array.from(el.querySelectorAll("li")).map((li) =>
    Array.from(li.querySelectorAll(".trunc, .relation-tag, .more")).map((s) => s.textContent?.trim()).join(" · "),
  );

test("Chain lists what it waits on above the bead and what it unlocks below", (t) => {
  const opened: string[] = [];
  const target = mountChain(t, { up: [step("a", "in CI"), step("b")], self: step("c", "shaping"), down: [step("d", "later")] }, opened);
  assert.deepEqual(rows(target), ["A · in CI", "B", "C · shaping", "D · later"]);
  assert.equal(target.querySelector("[aria-current]")?.textContent?.trim().startsWith("C"), true);
  assert.equal(target.querySelectorAll("button").length, 3);
  target.querySelectorAll<HTMLButtonElement>("button")[2].click();
  assert.deepEqual(opened, ["d"]);
});

test("Chain folds a long middle behind N more until clicked, then focuses the first bead it held", async (t) => {
  const up = "abcdefghi".split("").map((id) => step(id));
  const target = mountChain(t, { up, self: step("z"), down: [] });
  assert.deepEqual(rows(target), ["A", "B", "C", "4 more", "H", "I", "Z"]);
  const more = target.querySelector<HTMLButtonElement>("button.more")!;
  more.focus();
  assert.equal(document.activeElement, more);
  more.click();
  await tick();
  assert.equal(rows(target).length, 10);
  assert.equal(target.querySelector("button.more"), null);
  assert.equal((document.activeElement as HTMLElement | null)?.dataset.id, "d");
});
