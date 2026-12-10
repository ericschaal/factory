import { test } from "node:test";
import assert from "node:assert/strict";
import { toastTimeout } from "./toast.ts";

test("success messages expire after five seconds", () => {
  assert.equal(toastTimeout(false), 5000);
});

test("error messages do not expire", () => {
  assert.equal(toastTimeout(true), null);
});
