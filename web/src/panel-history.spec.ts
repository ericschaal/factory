import assert from "node:assert/strict";
import { setImmediate } from "node:timers/promises";
import { afterEach, test, vi } from "vitest";
import { mount, tick, unmount } from "svelte";
import BeadCard from "./BeadCard.svelte";
import Panel from "./Panel.svelte";
import PanelHarness from "./PanelHarness.svelte";

afterEach(() => vi.unstubAllGlobals());

const time = "2026-12-08T08:00:00Z";
const detail = {
  id: "b-1", title: "First bead", type: "task", priority: 2, column: "later",
  updated: time, hash: "guard", canQueue: true,
  history: [
    { time, what: "You answered", detail: "Go ahead" },
    { time, what: "CI failed" },
  ],
};

const detailPath = "/api/bead?repo=app&id=b-1";
const commentsPath = "/api/bead/comments?repo=app&id=b-1";
const merged = [
  { time, what: "comment", who: "Lead", detail: "Go ahead" },
  { time, what: "CI failed" },
  { time, what: "comment", who: "Lead", detail: "Another note" },
];

function deferredResponse() {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => { resolve = done; });
  return { promise, resolve };
}

function openPanel() {
  const target = document.createElement("div");
  document.body.append(target);
  const panel = mount(Panel, {
    target,
    intro: false,
    props: {
      repo: "app", id: detail.id, mark: undefined, onBoard: undefined, boardRead: 0, beads: undefined,
      onopen() {}, onclose() {}, onsaid() {}, onmove() {},
    },
  });
  return {
    target,
    async close() {
      await unmount(panel);
      target.remove();
    },
  };
}

for (const fails of [false, true]) {
  test(fails ? "the comments error stays in History" : "merged History arrives after details and actions", async ({ onTestFinished }) => {
    const pending = deferredResponse();
    const calls: string[] = [];
    vi.stubGlobal("fetch", (path: string) => {
      calls.push(path);
      if (path === detailPath) return Promise.resolve(Response.json(detail));
      assert.equal(path, commentsPath);
      return calls.length === 2 ? pending.promise : Promise.resolve(Response.json(merged));
    });

    const { target, close } = openPanel();
    onTestFinished(close);

    await setImmediate();
    await tick();
    assert.deepEqual(calls, [detailPath, commentsPath]);
    assert.equal(target.querySelector("h2")?.textContent, "First bead");
    const queue = [...target.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Queue it");
    assert.equal(queue?.disabled, false);
    const history = [...target.querySelectorAll("details")].find((fold) => fold.querySelector("summary")?.textContent?.startsWith("History"));
    assert.ok(history);
    assert.equal(history.open, false);
    assert.match(history.textContent!, /Loading comments/);
    assert.equal(history.querySelector(".count")?.textContent, "2");
    history.open = true;

    pending.resolve(fails
      ? Response.json({ error: "bd failed" }, { status: 422 })
      : Response.json(merged));
    await setImmediate();
    await tick();
    assert.equal(history.open, true);
    assert.equal(queue.disabled, false);
    assert.equal(target.querySelector(".read-error"), null);
    assert.equal(history.querySelector(".count")?.textContent, fails ? "2" : "3");
    assert.doesNotMatch(history.textContent!, /Loading comments/);
    if (fails) {
      assert.match(history.textContent!, /Could not load comments/);
      assert.match(history.textContent!, /You answered/);
      const retry = [...history.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Retry comments");
      assert.ok(retry);
      retry.click();
      await setImmediate();
      await tick();
      assert.deepEqual(calls, [detailPath, commentsPath, commentsPath]);
      assert.doesNotMatch(history.textContent!, /Could not load comments|You answered/);
      assert.match(history.textContent!, /Another note/);
      assert.equal(queue.disabled, false);
    } else {
      assert.doesNotMatch(history.textContent!, /You answered/);
      assert.match(history.textContent!, /Another note/);
    }
    assert.match(history.textContent!, /CI failed/);
  });
}


test("closing the panel aborts details and suppresses comments after a late response", async () => {
  const pending = deferredResponse();
  const fetch = vi.fn((_path: string, _init: RequestInit) => pending.promise);
  vi.stubGlobal("fetch", fetch);
  const { close } = openPanel();
  await tick();
  await close();
  assert.equal(fetch.mock.calls[0][1].signal?.aborted, true);
  pending.resolve(Response.json(detail));
  await setImmediate();
  assert.deepEqual(fetch.mock.calls.map(([path]) => path), [detailPath]);
});

test("refreshing and closing the panel abort obsolete comments", async ({ onTestFinished }) => {
  const old = deferredResponse();
  const signals: AbortSignal[] = [];
  vi.stubGlobal("fetch", (path: string, init: RequestInit) => {
    if (path === detailPath) return Promise.resolve(Response.json(detail));
    if (path === "/api/queue") return Promise.resolve(Response.json({}));
    assert.equal(path, commentsPath);
    assert.ok(init.signal);
    signals.push(init.signal);
    return signals.length === 1 ? old.promise : deferredResponse().promise;
  });
  const { target, close } = openPanel();
  let closed = false;
  onTestFinished(async () => { if (!closed) await close(); });
  await setImmediate();
  await tick();
  const queue = [...target.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Queue it");
  assert.ok(queue);
  queue.click();
  await setImmediate();
  await tick();
  assert.deepEqual(signals.map((signal) => signal.aborted), [true, false]);
  old.resolve(Response.json(merged));
  await setImmediate();
  await tick();
  assert.doesNotMatch(target.textContent!, /Another note/);
  await close();
  closed = true;
  assert.equal(signals[1].aborted, true);
});

for (const initial of [merged, []]) {
  test(initial.length ? "a move keeps merged History visible during refresh" : "a move does not flash an empty History fold", async ({ onTestFinished }) => {
    const next = deferredResponse();
    const calls: string[] = [];
    vi.stubGlobal("fetch", (path: string) => {
      calls.push(path);
      if (path === detailPath) return Promise.resolve(Response.json({ ...detail, history: initial.length ? detail.history : [] }));
      if (path === "/api/queue") return Promise.resolve(Response.json({}));
      assert.equal(path, commentsPath);
      return calls.length === 2 ? Promise.resolve(Response.json(initial)) : next.promise;
    });

    const { target, close } = openPanel();
    onTestFinished(close);
    const historyFold = () => [...target.querySelectorAll("details")].find((fold) => fold.querySelector("summary")?.textContent?.startsWith("History"));

    await setImmediate();
    await tick();
    const history = historyFold();
    assert.equal(history?.querySelector(".count")?.textContent, initial.length ? "3" : undefined);
    if (history) history.open = true;

    const queue = [...target.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Queue it");
    assert.ok(queue);
    queue.click();
    await setImmediate();
    await tick();

    assert.deepEqual(calls, [detailPath, commentsPath, "/api/queue", detailPath, commentsPath]);
    assert.ok(historyFold() === history);
    assert.doesNotMatch(target.textContent!, /Loading comments|You answered/);
    if (history) {
      assert.equal(history.open, true);
      assert.equal(history.querySelector(".count")?.textContent, "3");
      assert.match(history.textContent!, /Another note/);
    }

    next.resolve(Response.json([{ time, what: "comment", who: "Lead", detail: "New history" }]));
    await setImmediate();
    await tick();
    assert.equal(historyFold()?.querySelector(".count")?.textContent, "1");
    assert.match(historyFold()!.textContent!, /New history/);
  });
}

for (const initial of [merged, []]) {
  test(initial.length ? "a failed refresh shows the queue event" : "a failed retry keeps empty History open", async ({ onTestFinished }) => {
    const retry = deferredResponse();
    const failure = () => Response.json({ error: "bd failed" }, { status: 422 });
    const calls: string[] = [];
    vi.stubGlobal("fetch", (path: string) => {
      calls.push(path);
      if (path === "/api/queue") return Promise.resolve(Response.json({}));
      if (path === detailPath) {
        const events = initial.length
          ? [...detail.history, { time, what: "You queued it" }]
          : [];
        return Promise.resolve(Response.json({ ...detail, history: calls.length === 1 ? [] : events }));
      }
      assert.equal(path, commentsPath);
      if (calls.length === 2) return Promise.resolve(Response.json(initial));
      return calls.length === 5 ? Promise.resolve(failure()) : retry.promise;
    });

    const { target, close } = openPanel();
    onTestFinished(close);
    const historyFold = () => [...target.querySelectorAll("details")].find((fold) => fold.querySelector("summary")?.textContent?.startsWith("History"));

    await setImmediate();
    await tick();
    const queue = [...target.querySelectorAll("button")].find((button) => button.textContent?.trim() === "Queue it");
    assert.ok(queue);
    queue.click();
    await setImmediate();
    await tick();

    const history = historyFold();
    assert.ok(history);
    assert.match(history.textContent!, /Could not load comments/);
    if (initial.length) {
      assert.match(history.textContent!, /You queued it/);
      assert.doesNotMatch(history.textContent!, /Another note/);
      return;
    }

    history.open = true;
    const button = history.querySelector("button");
    assert.equal(button?.textContent?.trim(), "Retry comments");
    button?.click();
    await setImmediate();
    await tick();
    assert.deepEqual(calls, [detailPath, commentsPath, "/api/queue", detailPath, commentsPath, commentsPath]);
    assert.ok(historyFold() === history);
    assert.equal(history.open, true);

    retry.resolve(failure());
    await setImmediate();
    await tick();
    assert.ok(historyFold() === history);
    assert.equal(history.open, true);
    assert.match(history.textContent!, /Could not load comments/);
  });
}

for (const supplier of [undefined, "origin", "description"] as const) {
  const resolvedInDetail = supplier !== undefined;
  const name = resolvedInDetail
    ? `the open panel tracks PR provenance from the ${supplier}`
    : "a newer read adds the origin PR to the card and the open panel";
  test(name, async ({ onTestFinished }) => {
    const fromPR = "https://github.com/acme/project/pull/349";
    const followUp = {
      ...detail,
      source: "follow-up",
      sourceMeans: "Filed off another bead’s work.",
      from: { id: "b-origin", title: "Original work" },
    };
    const complete = { ...followUp, fromPR, fromPRSource: supplier ?? "origin" as const, fromOriginRead: true };
    const fetch = vi.fn((path: string) => Promise.resolve(Response.json(path === detailPath ? {
      ...(resolvedInDetail ? complete : followUp), read: 1,
    } : [])));
    vi.stubGlobal("fetch", fetch);

    const media = window.matchMedia.bind(window);
    const motion = vi.spyOn(window, "matchMedia").mockImplementation((query) => media(query.includes("reduce") ? "all" : query));
    const target = document.createElement("div");
    document.body.append(target);
    const panel = mount(PanelHarness, { target, props: { repo: "app", onsaid() {}, onmove() {} } });
    onTestFinished(async () => {
      await unmount(panel);
      target.remove();
      motion.mockRestore();
    });
    const originLinks = () => [...target.querySelectorAll<HTMLAnchorElement>("p.meta a")];

    panel.open(detail.id, resolvedInDetail ? complete : followUp);
    await setImmediate();
    await tick();
    assert.deepEqual(originLinks().map((a) => a.textContent), resolvedInDetail ? ["#349", "b-origin"] : ["b-origin"]);

    panel.refresh(resolvedInDetail ? {
      ...followUp,
      from: { id: "b-origin", title: "" },
      fromPR: supplier === "origin" ? "#349" : undefined,
      fromPRNumber: supplier === "origin" ? "#349" : undefined,
      fromDescriptionUnread: supplier === "description",
    } : complete);
    await tick();
    const links = originLinks();
    assert.deepEqual(links.map((a) => [a.textContent, a.getAttribute("href")]), [
      ["#349", fromPR],
      ["b-origin", "#key=&bead=app/b-origin"],
    ]);
    assert.equal(links[1].title, "Original work");
    const line = links[0].parentElement?.textContent?.trim();
    assert.equal(line, "Filed off another bead’s work. From #349 (b-origin).");
    assert.equal(fetch.mock.calls.filter(([path]) => path === detailPath).length, 1);

    if (supplier === "description") {
      panel.refresh(complete);
      await tick();
      assert.equal(originLinks()[0].href, fromPR);

      const descriptionUnread = { ...followUp, fromDescriptionUnread: true, fromOriginRead: true };
      panel.refresh(descriptionUnread);
      await tick();
      assert.deepEqual(originLinks().map((a) => [a.textContent, a.getAttribute("href")]), [
        ["#349", fromPR],
        ["b-origin", "#key=&bead=app/b-origin"],
      ]);
      assert.equal(originLinks()[1].title, "Original work");
    }
    const mountCard = (bead: typeof followUp) => mount(BeadCard, {
      target,
      props: {
        bead, beads: undefined, repo: "app", showId: false, cardKey: "app/b-1", open: true,
        mark: undefined, onopen() {}, onrelated() {}, ondependencies() {}, onmerge() {},
        onhover: () => ({ destroy() {} }),
      },
    });
    panel.refresh(complete);
    let card = mountCard(complete);
    onTestFinished(() => unmount(card));
    await tick();
    assert.equal(target.querySelector(".source-tag")?.getAttribute("title"), line);

    if (supplier === "origin") {
      for (const fromDescriptionUnread of [false, true]) {
        const removed = { ...followUp, fromOriginRead: true, fromDescriptionUnread };
        panel.refresh(removed);
        await unmount(card);
        card = mountCard(removed);
        await tick();
        const remaining = originLinks();
        assert.deepEqual(remaining.map((a) => [a.textContent, a.getAttribute("href")]), [
          ["b-origin", "#key=&bead=app/b-origin"],
        ]);
        const updatedLine = remaining[0].parentElement?.textContent?.trim();
        assert.equal(updatedLine, "Filed off another bead’s work. From b-origin.");
        assert.equal(target.querySelector(".source-tag")?.getAttribute("title"), updatedLine);
        assert.equal(fetch.mock.calls.filter(([path]) => path === detailPath).length, 1);
      }
    }
  });
}

test("the open panel keeps the recorded PR number through partial origin refreshes", async ({ onTestFinished }) => {
  const fromPR = "https://github.com/acme/project/pull/349";
  const followUp = {
    ...detail,
    source: "follow-up",
    sourceMeans: "Filed off another bead’s work.",
    from: { id: "b-origin", title: "Original work" },
  };
  const described = { ...followUp, fromPR: "#349", fromPRNumber: "#349", fromPRSource: "description" as const };
  const fetch = vi.fn((path: string) => Promise.resolve(Response.json(path === detailPath ? {
    ...described, read: 1,
  } : [])));
  vi.stubGlobal("fetch", fetch);

  const media = window.matchMedia.bind(window);
  const motion = vi.spyOn(window, "matchMedia").mockImplementation((query) => media(query.includes("reduce") ? "all" : query));
  const target = document.createElement("div");
  document.body.append(target);
  const panel = mount(PanelHarness, { target, props: { repo: "app", onsaid() {}, onmove() {} } });
  onTestFinished(async () => {
    await unmount(panel);
    target.remove();
    motion.mockRestore();
  });
  const prLink = () => [...target.querySelectorAll<HTMLAnchorElement>("p.meta a")].find((a) => a.textContent === "#349");
  const sourceLine = () => [...target.querySelectorAll("p.meta")].find((p) => p.textContent?.includes("Filed off"))?.textContent?.trim();

  panel.open(detail.id, described);
  await setImmediate();
  await tick();
  assert.equal(prLink(), undefined);
  assert.equal(sourceLine(), "Filed off another bead’s work. From #349 (b-origin).");

  const partial = { ...followUp, fromDescriptionUnread: true, fromOriginRead: true };
  for (const url of [fromPR, undefined, "https://github.com/acme/project/pull/350"]) {
    panel.refresh({ ...partial, fromPR: url, fromPRSource: url ? "origin" : undefined });
    await tick();
    assert.equal(prLink()?.href, url === fromPR ? fromPR : undefined);
    assert.equal(sourceLine(), "Filed off another bead’s work. From #349 (b-origin).");
  }
  assert.equal(fetch.mock.calls.filter(([path]) => path === detailPath).length, 1);
});
