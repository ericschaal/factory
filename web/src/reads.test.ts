import { test } from "node:test";
import assert from "node:assert/strict";
import { announcedVersion, onAnnounce } from "./reads.ts";

test("an announced version the shown board has or passed is skipped", () => {
  assert.equal(onAnnounce(5, 5, false), "skip");
  assert.equal(onAnnounce(4, 5, false), "skip");
  assert.equal(onAnnounce(5, 5, true), "skip");
});

test("a newer announced version is read", () => {
  assert.equal(onAnnounce(6, 5, false), "read");
  assert.equal(onAnnounce(1, undefined, false), "read");
});

test("a newer announced version waits for the read in flight", () => {
  assert.equal(onAnnounce(6, 5, true), "after");
  assert.equal(onAnnounce(1, undefined, true), "after");
});

test("after the read in flight returns, only a version still below the announced one reads again", () => {
  assert.equal(onAnnounce(6, 5, false), "read");
  assert.equal(onAnnounce(6, 6, false), "skip");
  assert.equal(onAnnounce(6, 7, false), "skip");
});

test("a missing or invalid id is read", () => {
  for (const id of ["", "x", "-1", "1.5", " 3"]) {
    assert.equal(announcedVersion(id), undefined, id);
  }
  assert.equal(announcedVersion("0"), 0);
  assert.equal(announcedVersion("42"), 42);
  assert.equal(onAnnounce(undefined, 5, false), "read");
  assert.equal(onAnnounce(undefined, 5, true), "read");
});
