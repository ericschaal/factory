import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import type { Bead, Detail, RepoBeads } from "./api.ts";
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

async function showBoard(t: TestContext, repos: RepoBeads[], detail?: Detail) {
  t.mock.method(window, "matchMedia", (query: string) => ({ matches: query.includes("reduce"), media: query }));
  Object.defineProperty(globalThis, "EventSource", { configurable: true, value: class { close() {} } });
  Object.defineProperty(globalThis, "history", { configurable: true, value: window.history });
  t.after(() => Reflect.deleteProperty(globalThis, "history"));
  t.mock.method(globalThis, "fetch", async (path: string) => {
    if (path === "/api/board") return Response.json({ version: 1, revision: 1, columns: [], repos });
    if (path.startsWith("/api/bead/comments?")) return Response.json([]);
    assert.ok(path.startsWith("/api/bead?") && detail, path);
    return Response.json(detail);
  });
  const app = mount(App, { target: document.body, intro: false });
  t.after(() => unmount(app));
  flushSync();
  await setImmediate();
}

test("a building card and its pull request are independent controls", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  const bead = { ...repo.beads[0], column: "building", pr: "https://github.com/acme/alpha/pull/42" };
  await showBoard(t, [{ ...repo, beads: [bead] }], bead);
  const pr = document.querySelector("main a")!;
  assert.equal(pr.getAttribute("href"), bead.pr);
  assert.equal(pr.closest('button, [role="button"]'), null);
  const opener = document.querySelector<HTMLButtonElement>("main button[data-key]")!;
  flushSync(() => opener.click());
  assert.equal(opener.getAttribute("aria-expanded"), "true");
  assert.match(location.hash, /bead=alpha\/alpha-card/);
  assert.equal(document.activeElement?.getAttribute("aria-label"), "Close");
});

test("cards show the source from the board and link its origins in the panel", async (t) => {
  location.hash = "#key=test&stage=queued&repo=alpha";
  const repo = pickerRepos[0];
  const from = { id: "original", title: "Original work" };
  const fromPR = "https://github.com/acme/alpha/pull/42";
  const bead = { ...repo.beads[0], column: "queued", source: "follow-up", sourceMeans: "Filed off another bead’s work.",
    from, fromPR, fromPRSource: "origin" as const, fromOriginRead: true };
  const old = { ...repo.beads[0], column: "queued", id: "old" };
  await showBoard(t, [{ ...repo, beads: [bead, old] }], { ...bead, read: repo.read });
  const tags = document.querySelectorAll<HTMLLabelElement>(".bead .source-tag");
  assert.equal(tags.length, 1);
  assert.equal(tags[0].textContent, "follow-up");
  assert.equal(tags[0].title, "Filed off another bead’s work. From #42 (original).");
  const control = document.getElementById(tags[0].htmlFor)!;
  assert.equal(control.dataset.key, "alpha/alpha-card");
  assert.match(control.getAttribute("aria-label")!, /follow-up/);
  assert.equal(document.getElementById(control.getAttribute("aria-describedby")!)?.textContent, tags[0].title);
  flushSync(() => control.click());
  assert.equal(document.querySelector(".panel hgroup p.meta a")?.parentElement?.textContent?.trim(), tags[0].title);
  await setImmediate();
  const links = document.querySelectorAll<HTMLAnchorElement>(".panel hgroup a");
  assert.equal(links.length, 2);
  assert.equal(links[0].href, fromPR);
  assert.equal(links[1].title, from.title);
  assert.equal(links[1].getAttribute("href"), "#key=test&bead=alpha/original&stage=queued&repo=alpha");
  flushSync(() => links[1].click());
  assert.match(location.hash, /bead=alpha\/original&stage=queued&repo=alpha/);
});

for (const mode of ["answer", "replan"]) {
  test(`Something else opens and focuses the custom ${mode} field`, async (t) => {
    location.hash = "#key=test";
    const repo = pickerRepos[0];
    const question = {
      id: "q", ask: "Which?", pick: "A", proposal: "", why: "",
      options: [{ letter: "A", choice: "Go ahead", consequence: "It starts." }],
    };
    const fields: Partial<Bead> = mode === "answer" ? { waiting: true, question } : { questions: 1, planQuestion: question };
    const bead = { ...repo.beads[0], ...fields, seen: "h" };
    await showBoard(t, [{ ...repo, beads: [bead] }], {
      ...bead, parent: undefined, hash: "h", planning: mode === "replan" ? [question] : undefined,
    });
    const write = Array.from(document.querySelectorAll("main button")).find((b) => b.textContent?.includes("Something else"));
    assert.ok(write);
    flushSync(() => write.click());
    await setImmediate();
    const text = document.querySelector("aside textarea");
    assert.ok(text);
    assert.equal(document.activeElement, text);
    assert.equal(document.querySelector<HTMLButtonElement>("aside .is-primary")?.disabled, true);
    assert.equal(document.querySelector<HTMLInputElement>("main input[type=radio]")?.checked, true);
  });
}

test("stage navigation starts at the top and clearing the filter keeps the current stage", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  await showBoard(t, [{ ...repo, beads: [
    ...repo.beads,
    { ...repo.beads[0], id: "finished", column: "done", title: "Fixed yesterday" },
  ] }]);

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

test("overview search includes Done and Later, without offering a bulk drop", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  await showBoard(t, [{ ...repo, beads: [
    { ...repo.beads[0], id: "job-1", title: "Complete", column: "done" },
    { ...repo.beads[0], id: "job-2", title: "Deferred", column: "later", staleLater: true },
  ] }]);
  const board = document.querySelector("main")!;
  const input = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  const filter = (text: string) => {
    input.value = text;
    flushSync(() => input.dispatchEvent(new Event("input")));
  };
  filter("JOB-");
  assert.match(board.textContent!, /Complete/);
  assert.match(board.textContent!, /Deferred/);
  assert.match(board.textContent!, /job-2/);
  assert.doesNotMatch(board.textContent!, /No card matches|Nothing needs you|Drop/);

  const queued = Array.from(document.querySelectorAll("nav button")).find((b) => b.textContent?.includes("Queued"));
  flushSync(() => queued!.click());
  assert.match(board.textContent!, /No matches in Queued/);
  const showAll = Array.from(board.querySelectorAll("button")).find((b) => b.textContent?.includes("Show all matches"));
  flushSync(() => showAll!.click());
  assert.equal(input.value, "JOB-");
  assert.match(board.textContent!, /Deferred/);

  filter("unmatched");
  assert.equal(board.textContent?.match(/No card matches/g)?.length, 1);
  assert.equal(board.querySelector('[aria-live="polite"]')?.textContent, "No card matches “unmatched”");
});

test("an idle board links to the build closest to merging", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  const review = { ...repo.beads[0], id: "job-1", title: "Reviewing", column: "building", stage: "review" as const };
  await showBoard(t, [{ ...repo, beads: [
    { ...review, id: "job-2", title: "Implementing", stage: "build" },
    review,
  ] }], review);
  const decisions = document.querySelector('[aria-label="Needs you"]')!;
  assert.match(decisions.textContent!, /Nothing needs you/);
  const link = decisions.querySelector("button")!;
  assert.equal(link.textContent?.trim(), "Reviewing");
  flushSync(() => link.click());
  assert.match(location.hash, /bead=alpha\/job-1/);
});

for (const count of [1, 2]) {
  test(`the header repo picker with ${count} configured repos`, async (t) => {
    location.hash = count === 2 ? "#key=test&repo=alpha" : "#key=test";
    await showBoard(t, pickerRepos.slice(0, count));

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

test("the merge view keeps the real head through filtering and opens it from a waiting PR", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  const rows = [
    { id: "one", title: "Zebra", pr: 1, next: "ci", ci: "running" },
    { id: "two", title: "Antelope", pr: 2, next: "behind", ci: "pass" },
  ].map((row) => ({ ...row, url: `https://github.com/acme/alpha/pull/${row.pr}`, main: "current", approved: true }));
  const beads = rows.map((r) => ({
    ...repo.beads[0], id: r.id, title: r.title, pr: r.url,
    source: r.id === "two" ? "audit" : undefined, sourceMeans: r.id === "two" ? "The code audit’s proposals." : undefined,
    column: "building", atMerge: true, stage: "merge" as const, signal: "Merging",
  }));
  const line = { v: 1, time: new Date().toISOString(), autoMerge: true, mergeQueue: false, line: rows, outside: [] };
  await showBoard(t, [{ ...repo, beads, line }], beads[0]);
  const main = document.querySelector("main")!;
  assert.match(main.querySelector(".bead")!.textContent!, /Zebra.*#1 in line.*Waiting for CI/s);
  assert.doesNotMatch(main.textContent!, /Merging|Next to merge/);
  flushSync(() => main.querySelector<HTMLButtonElement>(".merge-summary")!.click());
  await setImmediate();
  assert.match(location.hash, /view=merge/);

  const search = document.querySelector<HTMLInputElement>("input[type=search]")!;
  search.value = "#2";
  flushSync(() => search.dispatchEvent(new Event("input")));
  const list = main.querySelectorAll("ol li");
  assert.equal(list.length, 2);
  assert.match(list[0].textContent!, /Zebra/);
  assert.equal(list[1].classList.contains("hit"), true);
  assert.match(list[1].textContent!, /Waiting for #1/);
  search.value = "audit";
  flushSync(() => search.dispatchEvent(new Event("input")));
  assert.equal(main.querySelectorAll("ol li").length, 2);
  assert.equal(main.querySelectorAll(".hit").length, 1);
  assert.equal(main.querySelector(".hit .source-tag")?.textContent, "audit");
  flushSync(() => list[1].querySelector<HTMLButtonElement>(".blocker")!.click());
  await setImmediate();
  assert.match(location.hash, /bead=alpha\/one&view=merge/);
  assert.match(document.querySelector(".merge-detail")!.textContent!, /Waiting for CI/);
  assert.match(document.querySelector(".merge-detail summary")!.textContent!, /1 PR waiting behind/);
  assert.match(document.querySelector(".merge-detail .related")!.textContent!, /#2 · Antelope/);
});

test("the merge filter finds the bead’s source and the PR number reported only in the merge line", async (t) => {
  location.hash = "#key=test&view=merge";
  const repo = pickerRepos[0];
  const bead = { ...repo.beads[0], column: "building", atMerge: true, source: "retro" };
  const row = { id: bead.id, title: bead.title, pr: 13, url: "https://github.com/acme/alpha/pull/13",
    approved: true, main: "current", ci: "pass", next: "ready" };
  const line = { v: 1, time: new Date().toISOString(), autoMerge: false, mergeQueue: false, line: [row], outside: [] };
  await showBoard(t, [{ ...repo, beads: [bead], line }]);
  const input = document.querySelector<HTMLInputElement>("input[type=search]")!;
  for (const query of ["retro", "#13"]) {
    input.value = query;
    flushSync(() => input.dispatchEvent(new Event("input")));
    assert.equal(document.querySelector(".mergeline .hit .source-tag")?.textContent, "retro", query);
    assert.match(document.querySelector("nav .attention")?.textContent ?? "", /1 needs your attention/, query);
  }
});

test("dependency navigation keeps sibling branches, scoped to the matching repository", async (t) => {
  location.hash = "#key=test&view=dependencies";
  const repos = pickerRepos.map((r) => {
    const start = { ...r.beads[0], id: "shared", needs: true, signal: "Answer needed" };
    const child = (id: string) => ({
      ...r.beads[0], id, column: "queued", title: `${r.name} ${id}`, waitsOn: [{ id: start.id, title: start.title }],
      source: r.name === "beta" && id === "one" ? "refine" : undefined,
    });
    return { ...r, beads: [start, child("one"), child("two")] };
  });
  await showBoard(t, repos, repos[1].beads[0]);
  const main = document.querySelector("main")!;
  assert.equal(main.querySelectorAll(".dependencies").length, 2);
  const input = document.querySelector<HTMLInputElement>("input[type=search]")!;
  input.value = "beta one";
  flushSync(() => input.dispatchEvent(new Event("input")));
  const mode = (name: string) => Array.from(main.querySelectorAll<HTMLButtonElement>(".switch button")).find((b) => b.textContent?.includes(name))!;
  flushSync(() => mode("Graph").click());
  assert.equal(main.querySelectorAll(".dependencies").length, 1);
  assert.equal(main.querySelectorAll(".node").length, 3);
  assert.equal(main.querySelectorAll(".diagram g").length, 2);
  assert.match(main.querySelector(".node.hit")!.textContent!, /beta one/);
  input.value = "refine";
  flushSync(() => input.dispatchEvent(new Event("input")));
  assert.equal(main.querySelectorAll(".node").length, 3);
  assert.equal(main.querySelector(".node.hit .source-tag")?.textContent, "refine");
  const parent = main.querySelector<HTMLButtonElement>('[data-key="beta/shared"]')!;
  assert.match(parent.textContent!, /Unlocks 2, beta one, beta two/);
  flushSync(() => parent.focus());
  assert.equal(main.querySelectorAll("g.lit").length, 2);
  flushSync(() => mode("List").click());
  assert.equal(main.querySelectorAll(".pair").length, 2);
  assert.equal(main.querySelector(".link.hit .source-tag")?.textContent, "refine");
  flushSync(() => main.querySelector<HTMLButtonElement>(".before button")!.click());
  await setImmediate();
  assert.match(location.hash, /bead=beta\/shared&view=dependencies/);
  assert.match(document.querySelector(".panel .name")!.textContent!, /Card from beta/);
});

test("the queue distinguishes work with a place from waits and links to the blocker", async (t) => {
  location.hash = "#key=test&stage=queued";
  const repo = pickerRepos[0];
  const action = { ...repo.beads[0], needs: true, signal: "Answer needed" };
  const waiting = { ...action, id: "waiting", title: "Blocked", column: "queued", needs: false, signal: "",
    waitsOn: [{ id: action.id, title: action.title }, { id: "unlisted", title: "Other blocker" }] };
  const ready = { ...waiting, id: "ready", title: "Ready", waitsOn: [], place: 1 };
  await showBoard(t, [{ ...repo, beads: [waiting, action, ready] }], action);
  const rail = document.querySelector(".rail")!;
  assert.match(rail.textContent!, /Ready.*Waiting on other work.*Blocked/s);
  const blocker = rail.querySelector<HTMLButtonElement>(".blocker")!;
  assert.match(blocker.textContent!, /Card from alpha.*Answer needed/s);
  flushSync(() => blocker.focus());
  assert.equal(document.querySelector(".you .relation-tag")?.textContent, "Needed first");
  assert.equal(blocker.closest(".head-row"), null);
  flushSync(() => blocker.click());
  await setImmediate();
  assert.match(location.hash, /bead=alpha\/alpha-card&stage=queued/);
  assert.match(document.querySelector(".panel .name")!.textContent!, /Card from alpha/);
});

test("viewing all blockers from the board focuses the matching node", async (t) => {
  location.hash = "#key=test";
  const repo = pickerRepos[0];
  const waiting = { ...repo.beads[0], id: "waiting", column: "queued",
    waitsOn: [{ id: "one", title: "First" }, { id: "two", title: "Second" }] };
  await showBoard(t, [{ ...repo, beads: [waiting] }]);
  flushSync(() => document.querySelector<HTMLButtonElement>(".more-deps")!.click());
  await setImmediate();
  assert.match(location.hash, /view=dependencies/);
  assert.equal((document.activeElement as HTMLElement)?.dataset.key, "alpha/waiting");
  assert.equal(document.querySelector(".panel"), null);
});

for (const state of ["current", "stale", "held", "missing"]) {
  test(`a ${state} merge update gives an accurate overview with no planning decisions`, async (t) => {
    location.hash = "#key=test";
    const repo = pickerRepos[0];
    const b = { ...repo.beads[0], column: "building", atMerge: true, stage: "merge" as const, signal: "Merging" };
    const time = new Date(Date.now() - (state === "stale" ? 600_000 : 0)).toISOString();
    const row = { id: b.id, title: b.title, pr: 13, url: "https://github.com/acme/alpha/pull/13", approved: true,
      main: "current" as const, ci: "pass" as const, next: state === "held" ? "held" as const : "ready" as const };
    const line = state === "missing" ? undefined : {
      v: 1, time, autoMerge: false, mergeQueue: false, held: state === "held" ? ["x"] : [], line: [row], outside: [],
    };
    await showBoard(t, [{ ...repo, beads: [b], line }]);
    const alert = document.querySelector(".you")!;
    assert.doesNotMatch(alert.textContent!, /Nothing needs you/);
    if (state === "current") {
      assert.match(alert.textContent!, /Ready for manual merge/);
      assert.equal(document.title, "(1) Factory board");
      flushSync(() => alert.querySelector("button")!.click());
      await setImmediate();
      assert.equal(document.querySelector(".next a")!.getAttribute("href"), row.url);
      assert.equal((document.activeElement as HTMLElement)?.dataset.key, "alpha/alpha-card");
    } else {
      assert.doesNotMatch(alert.textContent!, /Ready for manual merge/);
      assert.equal(document.title, "Factory board");
      assert.match(alert.textContent!, state === "held" ? /on hold/ : state === "stale" ? /out of date/ : /Awaiting/);
    }
  });
}

test("Usage switches period and grouping without changing repo scope", async (t) => {
  location.hash = "#key=test&view=usage&repo=alpha";
  const total = { runs: 2, seconds: 100, usd: 1.2, estimated: 1.2, missing: 1, unknown: 1,
    inferred: 1, changes: 1, reworkUSD: .3, cache_read: 900, output: 100 };
  const all = { total, models: [{ ...total, label: "codex:gpt-6.2-sol" }], stages: [{ ...total, label: "changes" }],
    days: [{ ...total, label: "2026-12-30" }], outcomes: { merged: 1, escalated: 0, escapes: 0, reviewed: 2, accepted: 1 } };
  const week = { ...all, total: { ...total, runs: 0 } };
  await showBoard(t, [{ ...pickerRepos[0], usage: { week, all } }, pickerRepos[1]]);
  const main = document.querySelector("main")!;
  assert.match(main.textContent!, /No completed runs/);
  const click = (name: string) => flushSync(() =>
    [...main.querySelectorAll("button")].find((b) => b.textContent!.trim() === name)!.click());
  click("All time");
  assert.match(main.textContent!, /≈\$1\.20\+/);
  assert.match(main.textContent!, /25\.0%/);
  assert.doesNotMatch(main.textContent!, /beta/);
  click("Model");
  assert.match(main.querySelector("table")!.textContent!, /codex:gpt-6.2-sol/);
  click("Day");
  assert.match(main.querySelector("table")!.textContent!, /2026-12-30/);
});

test("bead card and detail show the same estimate, duration and model attribution", async (t) => {
  location.hash = "#key=test&stage=queued&repo=alpha";
  const repo = pickerRepos[0];
  const usage = { runs: 1, seconds: 73, usd: .25, estimated: .25, missing: 0, unknown: 0,
    inferred: 1, changes: 0, reworkUSD: 0, input: 10, output: 8 };
  const bead = { ...repo.beads[0], column: "queued", usage };
  const runs = [{ id: "r", stage: "review", time: "2026-12-30T12:00:00Z", outcome: "ended", total: usage,
    models: [{ model: "codex:example", inferred: true, input: 10, output: 8, estimated_usd: .25 }] }];
  await showBoard(t, [{ ...repo, beads: [bead] }], { ...bead, runs });
  assert.match(document.querySelector(".bead .foot")!.textContent!, /≈\$0.25 · 1m 13s/);
  flushSync(() => document.querySelector<HTMLButtonElement>("main button[data-key]")!.click());
  await setImmediate();
  const panel = document.querySelector(".panel")!;
  assert.match(panel.textContent!, /review · ≈\$0.25 · 1m 13s/);
  assert.match(panel.textContent!, /codex:example \(inferred\)/);
  assert.match(panel.textContent!, /10 in · 8 out/);
});

async function controlledBoard(t: TestContext, endpoint: string) {
  t.mock.method(window, "matchMedia", (query: string) => ({ matches: query.includes("reduce"), media: query }));
  let stream: { onmessage: (e: MessageEvent) => void };
  class Events {
    onmessage = (_: MessageEvent) => {};
    constructor() { stream = this; }
    close() {}
  }
  Object.defineProperty(globalThis, "EventSource", { configurable: true, value: Events });
  type Pending = { resolve: (r: Response) => void; reject: (e: Error) => void };
  const reads: Pending[] = [];
  const answers: (Pending & { body: unknown })[] = [];
  t.mock.method(globalThis, "fetch", (path: string, init?: RequestInit) => new Promise<Response>((resolve, reject) => {
    if (path === "/api/board") reads.push({ resolve, reject });
    else {
      assert.equal(path, endpoint);
      answers.push({ resolve, reject, body: JSON.parse(String(init?.body)) });
    }
  }));
  const app = mount(App, { target: document.body, intro: false });
  t.after(() => unmount(app));
  flushSync();

  let revision = 0;
  async function settle() {
    await setImmediate();
    flushSync();
  }
  async function respond(version: number, settled: boolean, repos: RepoBeads[]) {
    const read = reads.shift();
    assert.ok(read, "no board read is out");
    read.resolve(Response.json({ version, settled, revision: ++revision, columns: [], repos }));
    await settle();
  }
  function refresh() {
    stream!.onmessage(new MessageEvent("message"));
  }
  return { answers, reads, respond, refresh, settle };
}

// A board with one idle goal, whose reads and goal answers the test settles
// one by one, in the order it chooses.
async function showGoalAsk(t: TestContext) {
  location.hash = "#key=test";
  const { answers, reads, respond, refresh, settle } = await controlledBoard(t, "/api/goal");
  // Answers the oldest read still out with a board of that version, the
  // repo as its read of that version left it unless as says otherwise.
  type Repo = { idle?: boolean; read?: number; error?: string };
  async function snapshot(version: number, settled: boolean, as: Repo = {}) {
    await respond(version, settled, [
      { name: "alpha", read: as.read ?? version, goals: [{ id: "export", goal: "Export reports" }], idle: as.idle === false ? [] : ["export"], beads: [], error: as.error },
    ]);
  }
  async function announce(version: number, settled: boolean, as: Repo = {}) {
    refresh();
    await snapshot(version, settled, as);
  }
  const button = (name: string) => {
    const found = [...document.querySelectorAll<HTMLButtonElement>(".goal-ask button")].find((b) => b.textContent?.trim() === name);
    assert.ok(found, `no ${name} button`);
    return found;
  };
  await snapshot(1, true);
  return { answers, reads, snapshot, announce, settle, button };
}

for (const [chosen, other, done] of [["Done", "Not yet", true], ["Not yet", "Done", false]] as const) {
  const marked = (ask: Awaited<ReturnType<typeof showGoalAsk>>, why: string) => {
    assert.equal(ask.button(chosen).getAttribute("aria-busy"), "true", why);
    assert.ok(ask.button(chosen).disabled && ask.button(other).disabled, why);
  };
  const unmarked = (ask: Awaited<ReturnType<typeof showGoalAsk>>, why: string) => {
    assert.equal(ask.button(chosen).getAttribute("aria-busy"), null, why);
    assert.ok(!ask.button(chosen).disabled && !ask.button(other).disabled, why);
  };

  test(`a goal answered ${chosen} stays marked until a settled board of the answer's version`, async (t) => {
    const ask = await showGoalAsk(t);
    unmarked(ask, "before the answer");
    flushSync(() => ask.button(chosen).click());
    marked(ask, "at once");
    assert.deepEqual(ask.answers.map((a) => a.body), [{ repo: "alpha", id: "export", done }]);

    ask.answers[0].resolve(Response.json({ version: 3, message: "Recorded" }));
    await ask.settle();
    marked(ask, "after the answer");
    assert.equal(document.querySelector('.toast [role="status"]')?.textContent, "Recorded");
    await ask.snapshot(2, true);
    marked(ask, "on an older board");
    await ask.announce(3, false);
    marked(ask, "on an unsettled board of the answer's version");
    flushSync(() => ask.button(chosen).click());
    flushSync(() => ask.button(other).click());
    assert.equal(ask.answers.length, 1);
    await ask.announce(3, true);
    unmarked(ask, "on a settled board of the answer's version");
  });

  test(`a goal answered ${chosen} loses its mark on a later settled board`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    ask.answers[0].resolve(Response.json({ version: 3 }));
    await ask.settle();
    await ask.snapshot(4, false);
    marked(ask, "on a later unsettled board");
    await ask.announce(4, true);
    unmarked(ask, "on a later settled board");
  });

  test(`a goal answered ${chosen} stays marked on a settled board whose repo did not read the answer`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    ask.answers[0].resolve(Response.json({ version: 3 }));
    await ask.settle();
    await ask.snapshot(3, true, { error: "bd: timeout" });
    marked(ask, "on a settled board whose repo has an error");
    await ask.announce(4, true, { read: 2 });
    marked(ask, "on a settled board with an older read of the repo");
    await ask.announce(5, true);
    unmarked(ask, "on a settled board whose repo read the answer");
  });

  test(`a goal answered ${chosen} can be asked again once an unsettled board has dropped the question`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    ask.answers[0].resolve(Response.json({ version: 3 }));
    await ask.settle();
    await ask.snapshot(3, false);
    marked(ask, "on an unsettled board that still asks");
    await ask.announce(3, false, { idle: false });
    assert.equal(document.querySelector(".goal-ask"), null);
    await ask.announce(4, false);
    unmarked(ask, "when the question comes back");
  });

  test(`a goal answered ${chosen} keeps its mark while the repo that dropped the question has an error`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    ask.answers[0].resolve(Response.json({ version: 3 }));
    await ask.settle();
    await ask.snapshot(3, false, { idle: false, error: "bd: timeout" });
    await ask.announce(3, false, { error: "bd: timeout" });
    marked(ask, "when the question comes back");
  });

  test(`a goal answered ${chosen} loses its mark with the answer when the settled board came first`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    await ask.announce(3, true);
    marked(ask, "while the answer is out");
    ask.answers[0].resolve(Response.json({ version: 3 }));
    await ask.settle();
    unmarked(ask, "after the answer");
  });

  test(`a goal answer of ${chosen} the factory refuses gives the buttons back and says why`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    marked(ask, "at once");
    ask.answers[0].resolve(Response.json({ version: 3, error: "the brief changed" }, { status: 422 }));
    await ask.settle();
    unmarked(ask, "after the refusal");
    assert.equal(document.querySelector('.toast [role="alert"]')?.textContent, "the brief changed");
    assert.equal(ask.reads.length, 0);
  });

  test(`a goal answer of ${chosen} that does not arrive gives the buttons back and says why`, async (t) => {
    const ask = await showGoalAsk(t);
    flushSync(() => ask.button(chosen).click());
    marked(ask, "at once");
    ask.answers[0].reject(new Error("network down"));
    await ask.settle();
    unmarked(ask, "after the failure");
    assert.equal(document.querySelector('.toast [role="alert"]')?.textContent, "Error: network down");
  });
}

const laterRepos = pickerRepos.map((repo) => ({
  ...repo,
  beads: [
    { ...repo.beads[0], column: "later", staleLater: true, seen: repo.name + "-seen" },
    { ...repo.beads[0], column: "later", id: "fresh" },
  ],
}));

function clickStale(selector = ".stale > button") {
  const button = document.querySelector<HTMLButtonElement>(selector);
  assert.ok(button, selector);
  flushSync(() => button.click());
}

test("Later dismisses bulk confirmation on search, repo, stage and history changes", async (t) => {
  location.hash = "#key=test&stage=later";
  await showBoard(t, laterRepos);
  function open(count: number) {
    assert.equal(document.querySelector(".stale > button")?.textContent?.trim(), `Drop ${count} untouched for 2 weeks`);
    clickStale();
    assert.ok(document.querySelector(".stale .confirm"));
  }
  open(2);
  const input = document.querySelector<HTMLInputElement>('input[type="search"]')!;
  input.value = "Card";
  flushSync(() => input.dispatchEvent(new Event("input")));
  open(2);
  const picker = document.querySelector<HTMLSelectElement>(".repo-picker")!;
  picker.value = "alpha";
  flushSync(() => picker.dispatchEvent(new Event("change", { bubbles: true })));
  open(1);
  const later = [...document.querySelectorAll("nav button")].find((b) => b.textContent?.includes("Later"))!;
  flushSync(() => later.click());
  assert.equal(document.querySelector(".stale"), null);
  flushSync(() => later.click());
  open(1);
  location.hash = "#key=test&stage=later";
  flushSync(() => window.dispatchEvent(new Event("popstate")));
  open(2);
});

test("Later cancels without a request and reconciles a partial drop across refreshes", async (t) => {
  location.hash = "#key=test&stage=later";
  const { answers, refresh, respond, settle } = await controlledBoard(t, "/api/drop-many");
  await respond(1, true, laterRepos);
  clickStale();
  clickStale(".stale .is-quiet");
  await settle();
  assert.equal(answers.length, 0);
  assert.equal(document.activeElement, document.querySelector(".stale > button"));

  clickStale();
  clickStale(".stale .is-danger");
  assert.equal(answers.length, 1);
  assert.deepEqual(answers[0].body, { beads: [
    { repo: "alpha", id: "alpha-card", seen: "alpha-seen" },
    { repo: "beta", id: "beta-card", seen: "beta-seen" },
  ] });
  const marks = () => [...document.querySelectorAll(".bead .mark")].map((el) => el.textContent);
  assert.deepEqual(marks(), ["Dropping…", "Dropping…"]);
  async function reload(repos: RepoBeads[]) {
    refresh();
    await respond(1, true, repos);
  }
  await reload(laterRepos.map((repo) => ({ ...repo, beads: [] })));
  assert.equal(document.querySelector(".stale"), null);
  await reload(laterRepos);
  assert.equal(document.querySelector(".stale .is-danger")?.getAttribute("aria-busy"), "true");
  assert.deepEqual(marks(), ["Dropping…", "Dropping…"]);

  const message = "Could not drop beta/beta-card";
  answers[0].resolve(Response.json({ version: 2, dropped: ["alpha/alpha-card"], failed: ["beta/beta-card"], message }));
  await settle();
  assert.deepEqual(marks(), ["Dropped"]);
  assert.ok(document.querySelector('[data-key="alpha/alpha-card"]')?.closest(".bead")?.querySelector(".mark"));
  assert.equal(document.querySelector(".toast.bad [role=alert]")?.textContent, message);
  assert.equal(document.querySelector(".stale [role=alert]")?.textContent, message);
  refresh();
  await respond(2, true, laterRepos.map((repo) => ({
    ...repo, read: 2, beads: repo.beads.filter((b) => b.id !== "alpha-card"),
  })));
  assert.deepEqual(marks(), []);
  assert.equal(document.querySelector(".stale [role=alert]")?.textContent, message);

  clickStale(".stale .is-danger");
  assert.deepEqual(answers[1].body, { beads: [{ repo: "beta", id: "beta-card", seen: "beta-seen" }] });
  answers[1].resolve(Response.json({ version: 3, dropped: ["beta/beta-card"], message: "Dropped 1" }));
  await settle();
  assert.equal(document.querySelector(".stale .confirm"), null);
  assert.equal(document.querySelector(".toast [role=status]")?.textContent, "Dropped 1");
});
