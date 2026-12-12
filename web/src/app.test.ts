import assert from "node:assert/strict";
import { test } from "node:test";
import { setImmediate } from "node:timers/promises";
import "./dom.ts";

location.hash = "#key=test";
const { flushSync, mount, unmount } = await import("svelte");
const { default: App } = await import("./App.svelte");

test("partial boards show loaded cards and the repos still loading, even with overlapping requests", async (t) => {
  let stream: { onmessage: (e: MessageEvent) => void };
  class Events {
    onmessage = (_: MessageEvent) => {};
    constructor() { stream = this; }
    close() {}
  }
  Object.defineProperty(globalThis, "EventSource", { configurable: true, value: Events });
  const requests: ((response: Response) => void)[] = [];
  t.mock.method(globalThis, "fetch", () => new Promise<Response>((resolve) => requests.push(resolve)));
  const app = mount(App, { target: document.body });
  t.after(() => unmount(app));
  flushSync();

  const fast = { name: "fast", read: 1, goals: [], idle: [], beads: [
    { id: "x", title: "A loaded card", column: "needs-you", type: "task", priority: 2, updated: "" },
  ] };
  async function answer(request: number, revision: number, slowRead: number) {
    requests[request](Response.json({ version: 1, revision, columns: [], repos: [
      fast, { name: "slow", read: slowRead, goals: [], idle: [], beads: [] },
    ] }));
    await setImmediate();
  }
  await answer(0, 1, 0);
  assert.match(document.body.textContent!, /A loaded card/);
  assert.match(document.body.textContent!, /Loading slow/);

  location.hash = "#key=test&repo=slow";
  window.dispatchEvent(new Event("popstate"));
  flushSync();
  assert.match(document.body.textContent!, /Loading slow/);
  assert.doesNotMatch(document.body.textContent!, /Nothing needs you/);

  assert.doesNotMatch(document.body.textContent!, /Nothing queued|Nothing filed|Nothing being built/);
  location.hash = "#key=test&repo=slow&stage=queued";
  window.dispatchEvent(new Event("popstate"));
  flushSync();
  assert.doesNotMatch(document.body.textContent!, /Nothing queued/);
  const search = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  search.value = "missing";
  search.dispatchEvent(new Event("input"));
  flushSync();
  assert.doesNotMatch(document.body.textContent!, /No card matches/);
  search.value = "";
  search.dispatchEvent(new Event("input"));
  flushSync();

  // Without an id, each announcement starts a read of its own.
  stream!.onmessage(new MessageEvent("message"));
  stream!.onmessage(new MessageEvent("message"));
  await answer(2, 2, 1);
  assert.match(document.body.textContent!, /Nothing needs you/);
  await answer(1, 1, 0);
  assert.doesNotMatch(document.body.textContent!, /Loading slow/);
  assert.match(document.body.textContent!, /Nothing needs you/);
});

const pickerRepos = ["alpha", "beta"].map((name) => ({
  name,
  read: 1,
  goals: [{ id: `${name}-goal`, goal: `${name} goal` }],
  idle: [],
  beads: [
    { id: `${name}-card`, title: `Card from ${name}`, column: "needs-you", type: "task", priority: 2, updated: "" },
  ],
}));

test("stage navigation starts at the top and clearing the filter keeps the current stage", async (t) => {
  location.hash = "#key=test";
  Object.defineProperty(globalThis, "EventSource", { configurable: true, value: class { close() {} } });
  Object.defineProperty(globalThis, "history", { configurable: true, value: window.history });
  t.after(() => Reflect.deleteProperty(globalThis, "history"));
  const repo = pickerRepos[0];
  t.mock.method(globalThis, "fetch", async () => Response.json({
    version: 1, revision: 1, columns: [], repos: [{ ...repo, beads: [
      ...repo.beads,
      { ...repo.beads[0], id: "finished", column: "done", title: "Fixed yesterday" },
    ] }],
  }));
  const app = mount(App, { target: document.body });
  t.after(() => unmount(app));
  flushSync();
  await setImmediate();

  const button = (text: string) => Array.from(document.querySelectorAll("nav button")).find((b) => b.textContent?.includes(text))!;
  const board = document.querySelector("main")!;
  board.scrollTop = 500;
  flushSync(() => button("Done").click());
  assert.equal(board.scrollTop, 0);
  assert.equal(button("Done").getAttribute("aria-pressed"), "true");
  assert.match(location.hash, /stage=done/);
  assert.match(board.textContent!, /Fixed yesterday/);

  const input = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  input.value = "missing";
  flushSync(() => input.dispatchEvent(new Event("input")));
  assert.doesNotMatch(board.textContent!, /Fixed yesterday/);
  flushSync(() => document.querySelector<HTMLButtonElement>('[aria-label="Clear filter"]')!.click());
  assert.equal(document.activeElement, input);
  assert.equal(input.value, "");
  assert.match(board.textContent!, /Fixed yesterday/);

  flushSync(() => button("Overview").click());
  assert.equal(button("Overview").getAttribute("aria-pressed"), "true");
  assert.doesNotMatch(location.hash, /stage=/);
  assert.doesNotMatch(board.textContent!, /Fixed yesterday/);
});

for (const count of [1, 2]) {
  test(`the header repo picker with ${count} configured repos`, async (t) => {
    location.hash = count === 2 ? "#key=test&repo=alpha" : "#key=test";
    class Events {
      close() {}
    }
    Object.defineProperty(globalThis, "EventSource", { configurable: true, value: Events });
    Object.defineProperty(globalThis, "history", { configurable: true, value: window.history });
    t.after(() => Reflect.deleteProperty(globalThis, "history"));
    t.mock.method(globalThis, "fetch", async () => Response.json({
      version: 1, revision: 1, columns: [], repos: pickerRepos.slice(0, count),
    }));
    const app = mount(App, { target: document.body });
    t.after(() => unmount(app));
    flushSync();
    await setImmediate();

    const header = document.querySelector("header")!;
    const picker = header.querySelector("select");
    assert.match(document.body.textContent!, /Card from alpha/);
    if (count === 1) {
      assert.equal(picker, null);
      return;
    }

    assert.ok(picker);
    const title = header.querySelector("h1")!;
    assert.equal(title.textContent, "Factory board");
    assert.equal(title.nextElementSibling, picker);
    assert.equal(picker.parentElement?.nextElementSibling, header.querySelector(".goals"));
    assert.equal(picker.closest(".header-right"), null);
    assert.equal(picker.getAttribute("aria-label"), "Show repo");
    assert.deepEqual(Array.from(picker.options, (option) => option.text), ["All repos", "alpha", "beta"]);
    assert.equal(picker.value, "alpha");
    assert.doesNotMatch(document.body.textContent!, /Card from beta/);

    picker.value = "beta";
    picker.dispatchEvent(new Event("change", { bubbles: true }));
    flushSync();

    assert.match(document.body.textContent!, /Card from beta/);
    assert.doesNotMatch(document.body.textContent!, /Card from alpha/);
    assert.equal(new URLSearchParams(location.hash.slice(1)).get("repo"), "beta");
  });
}
