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
