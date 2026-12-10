import { test } from "node:test";
import assert from "node:assert/strict";
import { boardTitle, connectionLabel } from "./board-status.ts";

test("the title shows the Needs you count when positive", () => {
  assert.equal(boardTitle(0), "Factory board");
  assert.equal(boardTitle(3), "(3) Factory board");
});

test("the connection label distinguishes initial and later connection attempts", () => {
  assert.equal(connectionLabel(false, false), "Connecting…");
  assert.equal(connectionLabel(true, true), "Live");
  assert.equal(connectionLabel(false, true), "Reconnecting…");
});
