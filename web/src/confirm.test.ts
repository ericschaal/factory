import assert from "node:assert/strict";
import { existsSync, readFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { test } from "node:test";
import { Window } from "happy-dom";
import { compile } from "svelte/compiler";

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith("./") && context.parentURL?.startsWith(new URL("./", import.meta.url).href)) {
      const file = new URL(specifier + ".ts", context.parentURL);
      if (existsSync(file)) return nextResolve(file.href, context);
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (!url.endsWith(".svelte")) return nextLoad(url, context);
    const source = readFileSync(new URL(url), "utf8");
    return { format: "module", source: compile(source, { filename: url }).js.code, shortCircuit: true };
  },
});

const window = new Window();
for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "HTMLTextAreaElement", "HTMLInputElement", "Text", "Comment", "Event", "customElements", "location"] as const) {
  Object.defineProperty(globalThis, name, { configurable: true, value: name === "window" ? window : window[name] });
}

const { flushSync, mount, tick, unmount } = await import("svelte");
const { default: Confirm } = await import("./Confirm.svelte");

test("Confirm shows the action, its progress, and any refusal", (t) => {
  const component = mount(Confirm, {
    target: document.body,
    props: {
      message: "This drops the bead.",
      label: "Drop bead",
      loading: true,
      error: "The factory refused.",
      onconfirm: () => assert.fail("confirmation is pending"),
      oncancel: () => assert.fail("cancellation is disabled while pending"),
      opener: () => undefined,
    },
  });
  t.after(() => unmount(component));
  flushSync();
  assert.equal(document.querySelector("p")?.textContent, "This drops the bead.");
  const confirm = document.querySelector<HTMLButtonElement>("button.is-danger")!;
  assert.equal(confirm.querySelector(".btn-label")?.textContent, "Drop bead");
  assert.equal(confirm.getAttribute("aria-busy"), "true");
  assert.equal(confirm.disabled, true);
  assert.ok(confirm.querySelector(".spinner"));
  assert.equal(document.querySelector("[role=alert]")?.textContent, "The factory refused.");
  const keep = document.querySelector<HTMLButtonElement>("button.is-quiet")!;
  assert.equal(keep.disabled, true);
  keep.click();
});

for (const method of ["Keep it", "Escape"]) {
  test(`Confirm restores focus to its opener after ${method}`, async () => {
    const opener = document.createElement("button");
    const target = document.createElement("div");
    document.body.append(target);
    let canceled = 0;
    const component = mount(Confirm, {
      target,
      props: {
        message: "This drops the bead.",
        label: "Drop bead",
        onconfirm: () => assert.fail("the action was canceled"),
        oncancel: () => {
          canceled++;
          void unmount(component);
          target.replaceWith(opener);
        },
        opener: () => opener,
      },
    });
    flushSync();
    const confirm = target.querySelector<HTMLButtonElement>("button.is-danger")!;
    assert.equal(document.activeElement, confirm);
    if (method === "Escape") {
      confirm.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    } else {
      target.querySelector<HTMLButtonElement>("button.is-quiet")!.click();
    }
    await tick();
    assert.equal(canceled, 1);
    assert.equal(document.activeElement, opener);
    opener.remove();
  });
}

test("Escape cancels panel Drop and Deny before closing the panel", async (t) => {
  const bead = {
    id: "b-1", title: "Test bead", type: "task", priority: 2, column: "needs-you",
    ready: true, meetsBar: true, toApprove: ["a risk"], updated: "2026-01-01",
  };
  t.mock.method(globalThis, "fetch", async () => Response.json(bead));
  const { default: Panel } = await import("./Panel.svelte");
  let closed = 0;
  const panel = mount(Panel, {
    target: document.body,
    intro: false,
    props: {
      repo: "app", id: bead.id, onBoard: bead, beads: undefined,
      onopen: () => {}, onclose: () => { closed++; }, onsaid: () => {}, onmove: () => {},
    },
  });
  t.after(() => unmount(panel));
  flushSync();
  await new Promise<void>((resolve) => setImmediate(resolve));
  await tick();

  const button = (label: string) => Array.from(document.querySelectorAll("button")).find((el) => el.textContent?.trim() === label)!;
  for (const [trigger, label] of [["Drop this bead", "Drop bead"], ["Deny", "Deny"]]) {
    button(trigger).click();
    await tick();
    const confirm = button(label);
    assert.equal(document.activeElement, confirm);
    const target = trigger === "Deny" ? window : confirm;
    target.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    await tick();
    assert.equal(closed, 0);
    assert.equal(document.activeElement, button(trigger));
  }
  window.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape" }));
  assert.equal(closed, 1);
});

test.after(() => window.close());
