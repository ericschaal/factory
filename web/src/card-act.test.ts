import assert from "node:assert/strict";
import { test } from "node:test";
import "./dom.ts";

const { flushSync, mount, tick, unmount } = await import("svelte");
const { default: CardAct } = await import("./CardAct.svelte");

test("a card sends its planner answer with the board guard", async (t) => {
  const calls: unknown[] = [];
  t.mock.method(globalThis, "fetch", async (path: string, init: RequestInit) => {
    calls.push({ path, method: init.method, body: JSON.parse(String(init.body)) });
    return Response.json({});
  });

  let opened = 0;
  const component = mount(CardAct, {
    target: document.body,
    props: {
      repo: "repo",
      bead: {
        id: "b-1", title: "Bead", type: "task", priority: 2, column: "needs-you", updated: "",
        seen: "board-hash", questions: 1,
        planQuestion: {
          ask: "Which path?", proposal: "Take B", why: "Fewer steps", pick: "B",
          options: [
            { letter: "A", choice: "Take A", consequence: "More steps" },
            { letter: "B", choice: "Take B", consequence: "Fewer steps" },
          ],
        },
      },
      moving: false,
      onopen: () => { opened++; },
      onact: async (act, call) => {
        assert.equal(act, "send");
        await call();
        return "";
      },
    },
  });
  t.after(() => unmount(component));
  flushSync();

  const [a, b] = document.querySelectorAll<HTMLInputElement>('input[type="radio"]');
  assert.equal(b.checked, true);
  const buttons = Array.from(document.querySelectorAll("button"));
  buttons.find((button) => button.textContent?.includes("Something else"))!.click();
  assert.equal(opened, 1);
  assert.equal(document.querySelector("textarea"), null);
  assert.equal(b.checked, true);
  assert.deepEqual(calls, []);

  a.click();
  await tick();
  buttons.find((button) => button.textContent?.includes("Send"))!.click();
  await tick();
  assert.deepEqual(calls, [{
    path: "/api/replan",
    method: "POST",
    body: { repo: "repo", id: "b-1", seen: "board-hash", answers: [{ choice: "A", text: "" }], note: "" },
  }]);
});
