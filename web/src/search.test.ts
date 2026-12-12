import { test } from "node:test";
import assert from "node:assert/strict";
import { matches } from "./search.ts";

test("matches", async (t) => {
  const card = { id: "factory-no7h", title: "Filter the board's cards" };
  const cases: [string, string, boolean][] = [
    ["empty text matches all", "", true],
    ["blank text matches all", "  ", true],
    ["by title", "board", true],
    ["by id", "no7h", true],
    ["title ignoring case", "FILTER", true],
    ["id ignoring case", "Factory-NO7", true],
    ["neither", "panel", false],
  ];
  for (const [name, text, want] of cases) {
    await t.test(name, () => assert.equal(matches(card, text), want));
  }
});

test("matches the PR number on both cards and line rows", () => {
  const card = { id: "x", title: "Test" };
  for (const pr of ["https://github.com/acme/factory/pull/42", "#42"]) {
    assert.ok(matches({ ...card, pr }, "#42"));
    assert.ok(matches({ ...card, pr }, "42"));
    assert.equal(matches({ ...card, pr }, "acme"), false);
  }
});

test("matches the displayed source without a client-side list of tags", () => {
  const card = { id: "x", title: "Test", source: "New source" };
  assert.ok(matches(card, "  NEW SOURCE "));
  assert.ok(matches(card, "sour"));
  assert.equal(matches({ ...card, source: undefined }, "source"), false);
});
