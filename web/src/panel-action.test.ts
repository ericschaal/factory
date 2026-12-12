import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import type { Detail } from "./api.ts";
import type { Mark } from "./pending.ts";
import { window } from "./dom.ts";

const { flushSync, mount, unmount } = await import("svelte");
const { fromStore, writable } = await import("svelte/store");
const { default: Panel } = await import("./Panel.svelte");

async function openPanel(t: TestContext, fields: Partial<Detail>, initialRead?: Promise<Response>, initialMark?: Mark) {
  const detail: Detail = {
    id: "b-1", title: "Bead", type: "task", priority: 2,
    column: "needs-you", updated: "", hash: "h1", ...fields,
  };
  let reads = 0;
  let respond = () => initialRead ?? Promise.resolve(Response.json(detail));
  t.mock.method(globalThis, "fetch", async (path: string) => {
    if (path.startsWith("/api/bead/comments?")) return Response.json([]);
    assert.match(path, /^\/api\/bead\?/);
    reads++;
    return respond();
  });
  const target = document.createElement("div");
  document.body.append(target);
  const mark = writable(initialMark);
  const current = fromStore(mark);
  const noop = () => {};
  const component = mount(Panel, {
    target,
    intro: false,
    props: {
      repo: "repo", id: detail.id,
      get mark() { return current.current; },
      onBoard: undefined, boardRead: 0, beads: undefined,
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
    detail,
    respondWith(next: () => Promise<Response>) { respond = next; },
    setMark(value: Mark | undefined) { flushSync(() => mark.set(value)); },
    confirmation: () => target.querySelector(".confirm"),
    button(label: string) {
      const match = Array.from(target.querySelectorAll("button")).find((b) => (b.getAttribute("aria-label") ?? b.textContent?.trim()) === label);
      assert.ok(match, `missing button: ${label}`);
      return match;
    },
    progress: () => target.querySelector(".card-progress"),
    announcement: () => target.querySelector('[role="status"].sr'),
    busy: () => target.querySelector("aside")?.getAttribute("aria-busy"),
    reads: () => reads,
  };
}

async function settle() {
  await new Promise<void>((resolve) => setImmediate(resolve));
  flushSync();
}

test("Close describes a card move already in progress when the panel opens", async (t) => {
  const panel = await openPanel(t, { ready: true }, undefined, { act: "approve" });
  const close = panel.button("Close");
  assert.equal(document.activeElement, close);
  const status = panel.announcement();
  assert.ok(status?.id);
  assert.equal(close.getAttribute("aria-describedby"), status.id);
  assert.equal(status.textContent, "Approving…");
  panel.setMark({ refused: "It changed" });
  assert.equal(close.hasAttribute("aria-describedby"), false);
});

test("Copy bead ID writes only the selected ID", async (t) => {
  const copied: string[] = [];
  t.mock.method(navigator.clipboard, "writeText", async (text: string) => { copied.push(text); });
  const panel = await openPanel(t, { id: "board-91" });
  panel.button("Copy bead ID").click();
  await settle();
  assert.deepEqual(copied, ["board-91"]);
});

test("starting and refusing a card move does not restart the initial detail read", async (t) => {
  const initial = Promise.withResolvers<Response>();
  const panel = await openPanel(t, { canQueue: true, ready: true }, initial.promise);
  assert.equal(panel.reads(), 1);
  panel.setMark({ act: "queue" });
  assert.equal(panel.reads(), 1);
  panel.setMark({ refused: "It changed" });
  assert.equal(panel.reads(), 1);
  initial.resolve(Response.json(panel.detail));
  await settle();
  assert.equal(panel.button("Queue it").disabled, false);
});

test("a card answer shows neutral progress and leaves a different panel draft disabled", async (t) => {
  const panel = await openPanel(t, {
    planning: [{
      ask: "What next?", pick: "A", proposal: "", why: "",
      options: [{ letter: "A", choice: "Close", consequence: "", then: "close" }],
    }],
  });
  const announcement = panel.announcement();
  assert.ok(announcement);
  assert.equal(announcement.textContent, "");
  panel.setMark({ act: "send" });
  assert.equal(panel.busy(), "true");
  assert.equal(panel.announcement(), announcement);
  assert.equal(announcement.closest("[aria-busy]"), null);
  assert.equal(announcement.textContent, "Sending answer…");
  assert.match(panel.progress()?.textContent ?? "", /Sending answer…/);
  assert.ok(panel.progress()?.querySelector(".spin"));
  assert.equal(panel.button("Close it").disabled, true);
  assert.equal(panel.button("Close it").querySelector(".spinner"), null);
  panel.setMark({ refused: "It changed" });
  assert.equal(panel.busy(), "false");
  assert.equal(panel.announcement(), announcement);
  assert.equal(announcement.textContent, "");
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

test("a cleared bulk-drop mark holds confirmation through a slow reread and a failed reread", async (t) => {
  const panel = await openPanel(t, { ready: true });
  flushSync(() => panel.button("Drop this bead").click());
  panel.setMark({ act: "drop" });
  assert.equal(panel.button("Keep it").disabled, true);
  const slow = Promise.withResolvers<Response>();
  panel.respondWith(() => slow.promise);
  panel.setMark(undefined);
  await settle();
  assert.equal(panel.reads(), 2);
  assert.equal(panel.button("Drop bead").disabled, true);
  slow.resolve(Response.json({ error: "Try again" }, { status: 500 }));
  await settle();
  assert.equal(panel.button("Drop bead").disabled, true);
  panel.respondWith(async () => Response.json(panel.detail));
  flushSync(() => panel.button("Retry").click());
  await settle();
  assert.equal(panel.reads(), 3);
  assert.equal(panel.button("Drop bead").disabled, false);
  assert.equal(panel.button("Keep it").disabled, false);
});

test("a changed bead resets the preserved bulk-drop confirmation", async (t) => {
  const panel = await openPanel(t, { ready: true });
  flushSync(() => panel.button("Drop this bead").click());
  panel.setMark({ act: "drop" });
  panel.respondWith(async () => Response.json({ ...panel.detail, hash: "h2" }));
  panel.setMark(undefined);
  await settle();
  assert.equal(panel.reads(), 2);
  assert.equal(panel.button("Drop this bead").disabled, false);
});

for (const method of ["Keep it", "Escape"]) {
  test(`${method} dismisses a stale drop confirmation after the reread fails`, async (t) => {
    const panel = await openPanel(t, { ready: true });
    flushSync(() => panel.button("Drop this bead").click());
    panel.respondWith(async () => Response.json({ error: "Try again" }, { status: 500 }));
    panel.setMark({ act: "drop" });
    panel.setMark(undefined);
    await settle();
    assert.equal(panel.button("Drop bead").disabled, true);
    const keep = panel.button("Keep it");
    assert.equal(keep.disabled, false);
    flushSync(() => {
      if (method === "Keep it") keep.click();
      else window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape" }));
    });
    assert.equal(panel.confirmation(), null);
    assert.equal(panel.button("Drop this bead").disabled, true);
    assert.equal(panel.button("Retry").disabled, false);
    await settle();
    assert.equal(document.activeElement === panel.button("Retry"), true);
  });
}

test("dismissing a drop confirmation during its reread focuses Close", async (t) => {
  const panel = await openPanel(t, { ready: true });
  flushSync(() => panel.button("Drop this bead").click());
  const reread = Promise.withResolvers<Response>();
  panel.respondWith(() => reread.promise);
  panel.setMark({ act: "drop" });
  panel.setMark(undefined);
  flushSync(() => panel.button("Keep it").click());
  await settle();
  assert.equal(document.activeElement === panel.button("Close"), true);
  reread.resolve(Response.json(panel.detail));
  await settle();
});
