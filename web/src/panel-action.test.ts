import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import type { Detail } from "./api.ts";
import type { Mark } from "./pending.ts";
import "./dom.ts";

const { flushSync, mount, unmount } = await import("svelte");
const { fromStore, writable } = await import("svelte/store");
const { default: Panel } = await import("./Panel.svelte");

async function openPanel(t: TestContext, fields: Partial<Detail>) {
  const detail: Detail = {
    id: "b-1", title: "Bead", type: "task", priority: 2,
    column: "needs-you", updated: "", hash: "h1", ...fields,
  };
  let reads = 0;
  t.mock.method(globalThis, "fetch", async () => {
    reads++;
    return Response.json(detail);
  });
  const target = document.createElement("div");
  document.body.append(target);
  const mark = writable<Mark | undefined>();
  const current = fromStore(mark);
  const noop = () => {};
  const component = mount(Panel, {
    target,
    intro: false,
    props: {
      repo: "repo", id: detail.id,
      get mark() { return current.current; },
      onBoard: undefined, beads: undefined,
      onopen: noop, onclose: noop, onsaid: noop,
      onmove: () => assert.fail("the panel must not submit a move"),
    },
  });
  t.after(async () => {
    await unmount(component);
    target.remove();
  });
  await settle();
  return {
    setMark(value: Mark | undefined) { flushSync(() => mark.set(value)); },
    button(label: string) {
      const match = Array.from(target.querySelectorAll("button")).find((b) => b.textContent?.trim() === label);
      assert.ok(match, `missing button: ${label}`);
      return match;
    },
    progress: () => target.querySelector(".card-progress"),
    busy: () => target.querySelector("aside")?.getAttribute("aria-busy"),
    reads: () => reads,
  };
}

async function settle() {
  await new Promise<void>((resolve) => setImmediate(resolve));
  flushSync();
}

test("a card answer shows neutral progress and leaves a different panel draft disabled", async (t) => {
  const panel = await openPanel(t, {
    planning: [{
      ask: "What next?", pick: "A", proposal: "", why: "",
      options: [{ letter: "A", choice: "Close", consequence: "", then: "close" }],
    }],
  });
  panel.setMark({ act: "send" });
  assert.equal(panel.busy(), "true");
  assert.match(panel.progress()?.textContent ?? "", /Sending answer…/);
  assert.ok(panel.progress()?.querySelector(".spin"));
  assert.equal(panel.button("Close it").disabled, true);
  assert.equal(panel.button("Close it").querySelector(".spinner"), null);
  panel.setMark({ refused: "It changed" });
  assert.equal(panel.busy(), "false");
  assert.equal(panel.button("Close it").disabled, false);
});

test("approval progress stays visible with Deny confirmation open", async (t) => {
  const panel = await openPanel(t, { meetsBar: true, ready: true, toApprove: ["a risk"] });
  flushSync(() => panel.button("Deny").click());
  panel.setMark({ act: "approve" });
  assert.match(panel.progress()?.textContent ?? "", /Approving…/);
  assert.ok(panel.progress()?.querySelector(".spin"));
  assert.equal(panel.button("Deny").disabled, true);
  assert.equal(panel.button("Keep it").disabled, true);
  panel.setMark({ act: "approve", version: 1 });
  await settle();
  assert.equal(panel.reads(), 2);
  assert.equal(panel.button("Approve").disabled, false);
});

test("a cleared bulk-drop mark rereads without discarding confirmation for unchanged details", async (t) => {
  const panel = await openPanel(t, { ready: true });
  flushSync(() => panel.button("Drop this bead").click());
  panel.setMark({ act: "drop" });
  assert.equal(panel.button("Keep it").disabled, true);
  panel.setMark(undefined);
  await settle();
  assert.equal(panel.reads(), 2);
  assert.equal(panel.button("Keep it").disabled, false);
});
