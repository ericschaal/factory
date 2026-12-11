import { test } from "node:test";
import assert from "node:assert/strict";
import { selected, type Own } from "./choices.ts";
import { window } from "./dom.ts";

const { flushSync, mount, unmount } = await import("svelte");
const { default: Choices } = await import("./Choices.svelte");

const options = [
  { letter: "A", choice: "Ship it", consequence: "It merges." },
  { letter: "B", choice: "Wait", consequence: "It sits.", waits: true },
];

test("selected", async (t) => {
  const cases: [string, string | undefined, string, Own, string][] = [
    ["nothing picked: the recommended", undefined, "A", "text", "A"],
    ["empty pick: the recommended", "", "B", "none", "B"],
    ["the lead's pick", "C", "A", "text", "C"],
    ["the lead's own words", "own", "A", "text", "own"],
    ["no recommendation, words allowed", "", "", "text", "own"],
    ["no recommendation, no words", undefined, "", "none", ""],
    ["no recommendation, handed on", undefined, "", () => {}, ""],
  ];
  for (const [name, value, pick, own, want] of cases) {
    await t.test(name, () => assert.equal(selected(value, pick, own), want));
  }
});

// The component keeps its picks itself: plain props here are not reactive,
// so the tests read them off the DOM.
function mountChoices(t: { after: (fn: () => void) => void }, own: Own, legend = "") {
  const target = document.createElement("div");
  document.body.append(target);
  const c = mount(Choices, {
    target,
    props: {
      options, pick: "A", name: "q", own, legend,
    },
  });
  t.after(() => { void unmount(c); target.remove(); });
  flushSync();
  return target;
}

const radios = (el: Element) => Array.from(el.querySelectorAll<HTMLInputElement>("input[type=radio]"));

test("Choices shows each option with its consequence and marks the recommended", (t) => {
  const target = mountChoices(t, "none", "Which way?");
  assert.equal(target.querySelector("legend")?.textContent, "Which way?");
  const rows = Array.from(target.querySelectorAll("label.option"));
  assert.deepEqual(rows.map((r) => r.querySelector(".choice")?.textContent), ["Ship it", "Wait"]);
  assert.deepEqual(rows.map((r) => r.querySelector(".why")?.textContent), ["It merges.", "It sits. It keeps waiting for you."]);
  assert.deepEqual(rows.map((r) => !!r.querySelector(".rec")), [true, false]);
  assert.deepEqual(radios(target).map((r) => r.checked), [true, false]);
  assert.ok(radios(target).every((r) => r.name === "q"));
});

test("Choices picks the row clicked anywhere", (t) => {
  const target = mountChoices(t, "none");
  target.querySelectorAll<HTMLElement>("label.option .why")[1].click();
  flushSync();
  assert.deepEqual(radios(target).map((r) => r.checked), [false, true]);
});

test("Choices takes the lead's words for Something else", (t) => {
  const target = mountChoices(t, "text");
  assert.equal(target.querySelector("textarea"), null);
  target.querySelectorAll<HTMLElement>("label.option")[2].click();
  flushSync();
  assert.deepEqual(radios(target).map((r) => r.checked), [false, false, true]);
  assert.ok(target.querySelector("textarea"));
});

test("Choices hands Something else on without a text box", (t) => {
  let opened = 0;
  const target = mountChoices(t, () => opened++);
  assert.equal(radios(target).length, 2);
  target.querySelector<HTMLButtonElement>("button.option")!.click();
  flushSync();
  assert.equal(opened, 1);
  assert.deepEqual(radios(target).map((r) => r.checked), [true, false]);
  assert.equal(target.querySelector("textarea"), null);
});

test.after(() => window.close());
