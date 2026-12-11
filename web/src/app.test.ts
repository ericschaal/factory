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
