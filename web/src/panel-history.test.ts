import assert from "node:assert/strict";
import { setImmediate } from "node:timers/promises";
import { test } from "node:test";
import "./dom.ts";

const { mount, tick, unmount } = await import("svelte");
const { default: Panel } = await import("./Panel.svelte");

for (const fails of [false, true]) {
  test(fails ? "the comments error stays in History" : "merged History arrives after details and actions", async (t) => {
    const time = "2026-12-08T08:00:00Z";
    const detail = {
      id: "b-1", title: "First bead", type: "task", priority: 2, column: "later",
      updated: time, hash: "guard", canQueue: true,
      history: [
        { time, what: "You answered", detail: "Go ahead" },
        { time, what: "CI failed" },
      ],
    };
    const pending = Promise.withResolvers<Response>();
    const calls: string[] = [];
    t.mock.method(globalThis, "fetch", (path: string) => {
      calls.push(path);
      if (path === "/api/bead?repo=app&id=b-1") return Promise.resolve(Response.json(detail));
      assert.equal(path, "/api/bead/comments?repo=app&id=b-1");
      return pending.promise;
    });

    const target = document.createElement("div");
    document.body.append(target);
    const panel = mount(Panel, {
      target,
      intro: false,
      props: {
        repo: "app", id: detail.id, onBoard: undefined, beads: undefined,
        onopen() {}, onclose() {}, onsaid() {}, onmove() {},
      },
    });
    t.after(async () => {
      await unmount(panel);
      target.remove();
    });

    await setImmediate();
    await tick();
    assert.deepEqual(calls, ["/api/bead?repo=app&id=b-1", "/api/bead/comments?repo=app&id=b-1"]);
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
      : Response.json([
        { time, what: "comment", who: "Lead", detail: "Go ahead" },
        { time, what: "CI failed" },
        { time, what: "comment", who: "Lead", detail: "Another note" },
      ]));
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
    } else {
      assert.doesNotMatch(history.textContent!, /You answered/);
      assert.match(history.textContent!, /Another note/);
    }
    assert.match(history.textContent!, /CI failed/);
  });
}
