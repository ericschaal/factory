import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import { window } from "./dom.ts";
import type { Bead, Detail } from "./api.ts";
import type { Step } from "./pending.ts";
import { readDeadline } from "./panel.ts";

const { flushSync, mount, tick, unmount } = await import("svelte");
const { default: PanelHarness } = await import("./PanelHarness.svelte");

const entry = (id: string, over: Partial<Bead> = {}): Bead => ({
  id, title: `Bead ${id}`, type: "task", priority: 2, column: "later", updated: "2026-12-08T10:00:00Z", seen: "h1", ...over,
});
const detail = (id: string, over: Partial<Detail> = {}): Detail => ({ ...entry(id), hash: "h1", description: `About ${id}`, ...over });

type Call = {
  path: string;
  method: string;
  signal?: AbortSignal;
  answer: (r: Response) => void;
};

// Fetch held open until the test answers it; an aborted read rejects as fetch does.
function fakeFetch(t: TestContext) {
  const calls: Call[] = [];
  t.mock.method(globalThis, "fetch", (path: string, init: RequestInit = {}) =>
    new Promise<Response>((resolve, reject) => {
      const signal = init.signal ?? undefined;
      signal?.addEventListener("abort", () => reject(signal.reason));
      calls.push({ path, method: init.method ?? "GET", signal, answer: resolve });
    }),
  );
  const reads = () => calls.filter((c) => c.path.startsWith("/api/bead?"));
  const commentReads = () => calls.filter((c) => c.path.startsWith("/api/bead/comments?"));
  return { calls, reads, commentReads };
}

async function settle() {
  for (let i = 0; i < 5; i++) {
    await tick();
    await new Promise((r) => setTimeout(r, 0));
  }
  flushSync();
}

function harness(t: TestContext) {
  // The panel slides in without motion, so closing it mid-slide cancels no animation.
  t.mock.method(window, "matchMedia", (query: string) => ({ matches: query.includes("reduce"), media: query }));
  const said: [string, boolean][] = [];
  const moves: Step[] = [];
  const h = mount(PanelHarness, {
    target: document.body,
    props: { repo: "repo", onsaid: (text, bad) => said.push([text, bad]), onmove: (s) => moves.push(s) },
  });
  t.after(() => unmount(h));
  return { h, said, moves };
}

const text = () => document.querySelector("aside")?.textContent ?? "";
const alert = () => document.querySelector(".read-error [role=alert]")?.textContent ?? "";

test("closing or switching away aborts the panel's read, and the next panel loads", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  assert.equal(reads().length, 1);
  const first = reads()[0];
  assert.equal(first.signal?.aborted, false);

  h.open("b", entry("b"));
  flushSync();
  assert.equal(first.signal?.aborted, true);
  assert.equal(reads().length, 2);
  reads()[1].answer(Response.json(detail("b")));
  await settle();
  assert.match(text(), /About b/);
  assert.equal(alert(), "");

  h.open("c", entry("c"));
  flushSync();
  const third = reads()[2];
  h.close();
  flushSync();
  assert.equal(third.signal?.aborted, true);
  await settle();
  assert.equal(document.querySelector("aside"), null);
});

test("snapshots of the same revision let the first read finish", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  h.refresh(entry("a", { signal: "Queued" }));
  flushSync();
  h.refresh(entry("a", { epic: "E" }));
  flushSync();
  assert.equal(reads().length, 1);
  assert.equal(reads()[0].signal?.aborted, false);

  reads()[0].answer(Response.json(detail("a")));
  await settle();
  assert.match(text(), /About a/);
  assert.equal(document.querySelector("aside")?.getAttribute("aria-busy"), "false");
  assert.equal(reads().length, 1);
});

test("the panel shows dependency links from a board entry newer than its read", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);
  const blocker = { id: "x", title: "Blocker" };

  h.open("a", entry("a", { waitsOn: [blocker] }));
  flushSync();
  // The blocker closes: the board drops the link, the bead's revision stays.
  h.refresh(entry("a"));
  flushSync();
  assert.equal(reads().length, 1);
  reads()[0].answer(Response.json(detail("a", { waitsOn: [blocker], read: 1 })));
  await settle();
  assert.match(text(), /About a/);
  assert.doesNotMatch(text(), /Blocker/);

  // Off the board, the read's links show.
  h.refresh(undefined);
  await settle();
  assert.match(text(), /Blocker/);
});

test("the panel shows the read's dependency links over board reads no newer than theirs", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);
  const blocker = { id: "x", title: "Blocker" };

  h.open("a", entry("a", { waitsOn: [blocker] }), [entry("x", { title: "Blocker", column: "building", unlocks: [{ id: "a", title: "Bead a" }] })]);
  flushSync();
  assert.match(document.querySelector(".chain")?.textContent ?? "", /Blocker/);
  // The read's links come from the board's read 3, after the blocker closed;
  // the page still shows read 1.
  reads()[0].answer(Response.json(detail("a", { read: 3 })));
  await settle();
  assert.match(text(), /About a/);
  assert.doesNotMatch(text(), /Blocker/);
  assert.equal(document.querySelector(".chain"), null);

  // A delayed board read 2, from before the blocker closed, changes nothing.
  h.refresh(entry("a", { waitsOn: [blocker] }), 2);
  await settle();
  assert.equal(reads().length, 1);
  assert.doesNotMatch(text(), /Blocker/);
  assert.equal(document.querySelector(".chain"), null);

  // Nor does a duplicate of read 3.
  h.refresh(entry("a", { waitsOn: [blocker] }), 3);
  await settle();
  assert.doesNotMatch(text(), /Blocker/);

  // A newer read of the board wins.
  h.refresh(entry("a", { unlocks: [{ id: "y", title: "Unlocked" }] }), 4);
  await settle();
  assert.equal(reads().length, 1);
  assert.match(text(), /Unlocked/);
  assert.doesNotMatch(text(), /Blocker/);
});

test("a late board refresh cannot restore links cleared by a live detail read", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);
  const blocker = { id: "x", title: "Closed blocker" };

  h.open("a");
  flushSync();
  reads()[0].answer(Response.json(detail("a", { read: 2 })));
  await settle();
  assert.match(text(), /About a/);

  h.refresh(entry("a", { waitsOn: [blocker] }), 2);
  await settle();
  assert.doesNotMatch(text(), /Closed blocker/);

  h.refresh(entry("a", { waitsOn: [{ id: "y", title: "Current blocker" }] }), 3);
  await settle();
  assert.match(text(), /Current blocker/);
  assert.doesNotMatch(text(), /Closed blocker/);
  assert.equal(reads().length, 1);
});

test("a read past its deadline shows an error, and Retry recovers", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  t.mock.timers.enable({ apis: ["setTimeout"] });
  h.open("a", entry("a"));
  flushSync();
  t.mock.timers.tick(readDeadline);
  t.mock.timers.reset();
  assert.equal(reads()[0].signal?.aborted, true);
  await settle();
  assert.equal(alert(), `Could not read a: Error: no answer in ${readDeadline / 1000}s`);

  // A snapshot at the same revision leaves the error and Retry up.
  h.refresh(entry("a", { signal: "Queued" }));
  await settle();
  assert.equal(reads().length, 1);
  assert.equal(alert(), `Could not read a: Error: no answer in ${readDeadline / 1000}s`);

  document.querySelector<HTMLButtonElement>(".read-error button")!.click();
  flushSync();
  assert.equal(reads().length, 2);
  reads()[1].answer(Response.json(detail("a")));
  await settle();
  assert.equal(alert(), "");
  assert.match(text(), /About a/);
});

test("a newer read aborts the old one, whose abort changes nothing", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  // Snapshots of the same revision let the read finish.
  h.refresh(entry("a", { signal: "Queued" }));
  flushSync();
  h.refresh(entry("a", { epic: "E" }));
  flushSync();
  assert.equal(reads().length, 1);
  const old = reads()[0];
  assert.equal(old.signal?.aborted, false);

  // A new revision supersedes it.
  h.refresh(entry("a", { updated: "2026-12-08T11:00:00Z", seen: "h2" }));
  flushSync();
  assert.equal(reads().length, 2);
  assert.equal(old.signal?.aborted, true);
  await settle();
  // The old read's abort neither shows an error nor ends the newer read's loading.
  assert.equal(alert(), "");
  assert.equal(document.querySelector("aside")?.getAttribute("aria-busy"), "true");

  reads()[1].answer(Response.json(detail("a", { hash: "h2", description: "Fresh words" })));
  await settle();
  assert.match(text(), /Fresh words/);
  assert.equal(document.querySelector("aside")?.getAttribute("aria-busy"), "false");
});

test("a superseded read whose body arrives anyway changes nothing", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  // The old read has its response and is reading the body when it is superseded.
  let body!: (d: Detail) => void;
  const late = new Promise<Detail>((resolve) => (body = resolve));
  let bodyRead = false;
  reads()[0].answer({ ok: true, json: () => ((bodyRead = true), late) } as unknown as Response);
  await settle();
  assert.equal(bodyRead, true);

  h.refresh(entry("a", { updated: "2026-12-08T11:00:00Z", seen: "h2" }));
  flushSync();
  assert.equal(reads().length, 2);
  assert.equal(reads()[0].signal?.aborted, true);

  body(detail("a", { description: "Stale words" }));
  await settle();
  assert.doesNotMatch(text(), /Stale words/);
  assert.equal(alert(), "");
  assert.equal(document.querySelector("aside")?.getAttribute("aria-busy"), "true");

  reads()[1].answer(Response.json(detail("a", { hash: "h2", description: "Fresh words" })));
  await settle();
  assert.match(text(), /Fresh words/);
  assert.equal(document.querySelector("aside")?.getAttribute("aria-busy"), "false");
});

test("a genuine read error shows, and Retry recovers", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  reads()[0].answer(Response.json({ error: "bd is down" }, { status: 500 }));
  await settle();
  assert.equal(alert(), "Could not read a: Error: bd is down");

  const retry = document.querySelector<HTMLButtonElement>(".read-error button")!;
  retry.click();
  flushSync();
  assert.equal(reads().length, 2);
  reads()[1].answer(Response.json(detail("a")));
  await settle();
  assert.equal(alert(), "");
  assert.match(text(), /About a/);
});

test("a move sent before the panel closes still reports, without reading the closed bead", async (t) => {
  const { calls, reads } = fakeFetch(t);
  const { h, said, moves } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  reads()[0].answer(Response.json(detail("a", { canLater: true })));
  await settle();

  Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("Not now"))!.click();
  flushSync();
  const later = calls.find((c) => c.path === "/api/later")!;
  assert.equal(later.signal, undefined);

  h.close();
  await settle();
  later.answer(Response.json({ version: 7, message: "Set aside" }));
  await settle();

  assert.deepEqual(said, [["Set aside", false]]);
  assert.deepEqual(moves, [{ act: "later" }, { answer: { version: 7, message: "Set aside" } }]);
  assert.equal(reads().length, 1);
});

test("Retry comments after a timed-out refresh reads them with a fresh signal", async (t) => {
  const { reads, commentReads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  reads()[0].answer(Response.json(detail("a")));
  await settle();
  assert.equal(commentReads().length, 1);

  // A newer revision's read cancels the comments, then times out.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  h.refresh(entry("a", { updated: "2026-12-08T11:00:00Z" }));
  flushSync();
  assert.equal(commentReads()[0].signal?.aborted, true);
  t.mock.timers.tick(readDeadline);
  t.mock.timers.reset();
  await settle();
  assert.match(alert(), /no answer/);

  const retry = Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("Retry comments"))!;
  assert.equal(retry.disabled, false);
  retry.click();
  flushSync();
  assert.equal(commentReads().length, 2);
  const again = commentReads()[1];
  assert.equal(again.signal?.aborted, false);
  again.answer(Response.json([{ time: "2026-12-08T10:30:00Z", who: "lead", what: "comment", detail: "Looks right" }]));
  await settle();
  assert.match(text(), /Looks right/);
});

test("closing the panel cancels a comments retry", async (t) => {
  const { reads, commentReads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a"));
  flushSync();
  reads()[0].answer(Response.json(detail("a")));
  await settle();
  commentReads()[0].answer(Response.json({ error: "bd is busy" }, { status: 500 }));
  await settle();
  Array.from(document.querySelectorAll("button")).find((b) => b.textContent?.includes("Retry comments"))!.click();
  flushSync();
  const retry = commentReads()[1];
  assert.equal(retry.signal?.aborted, false);

  h.close();
  flushSync();
  assert.equal(retry.signal?.aborted, true);
});

test("a drop failure on the board shows over an older read at the same revision", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a", { dropping: true }));
  flushSync();
  h.refresh(entry("a", { dropping: true, dropFailed: true }));
  flushSync();
  assert.equal(reads().length, 1);
  reads()[0].answer(Response.json(detail("a", { dropping: true })));
  await settle();
  assert.match(text(), /The drop failed/);
  assert.doesNotMatch(text(), /Being dropped/);
});

test("a drop failure on the board shows while a read without a hash refreshes", async (t) => {
  const { reads } = fakeFetch(t);
  const { h } = harness(t);

  h.open("a", entry("a", { seen: undefined, column: "queued", dropping: true }));
  flushSync();
  reads()[0].answer(Response.json(detail("a", { hash: undefined, column: "queued", dropping: true })));
  await settle();
  assert.match(text(), /Being dropped/);

  // The drop fails: the card moves to Needs you with a hash, at the same time.
  h.refresh(entry("a", { seen: "h9", column: "needs-you", dropping: true, dropFailed: true }));
  await settle();
  assert.equal(reads().length, 2);
  assert.match(text(), /The drop failed/);
});
