import { test } from "node:test";
import assert from "node:assert/strict";
import { announcedVersion, goalAnswerShown, onAnnounce } from "./reads.ts";

const settled = (version: number) => ({ version, settled: true });
const unsettled = (version: number) => ({ version, settled: false });

test("an announced version the shown board has settled or passed is skipped", () => {
  assert.equal(onAnnounce(5, settled(5), false), "skip");
  assert.equal(onAnnounce(4, settled(5), false), "skip");
  assert.equal(onAnnounce(4, unsettled(5), false), "skip");
  assert.equal(onAnnounce(5, settled(5), true), "skip");
});

test("a newer announced version is read", () => {
  assert.equal(onAnnounce(6, settled(5), false), "read");
  assert.equal(onAnnounce(1, undefined, false), "read");
});

test("the announced version of an unsettled board is read, since later publications of it can change its repos", () => {
  assert.equal(onAnnounce(5, unsettled(5), false), "read");
  assert.equal(onAnnounce(5, unsettled(5), true), "after");
});

test("a newer announced version waits for the read in flight", () => {
  assert.equal(onAnnounce(6, settled(5), true), "after");
  assert.equal(onAnnounce(1, undefined, true), "after");
});

test("after the read in flight returns, only a version still below the announced one reads again", () => {
  assert.equal(onAnnounce(6, settled(5), false), "read");
  assert.equal(onAnnounce(6, settled(6), false), "skip");
  assert.equal(onAnnounce(6, settled(7), false), "skip");
});

test("a missing or invalid id is read", () => {
  for (const id of ["", "x", "-1", "1.5", " 3"]) {
    assert.equal(announcedVersion(id), undefined, id);
  }
  assert.equal(announcedVersion("0"), 0);
  assert.equal(announcedVersion("42"), 42);
  assert.equal(onAnnounce(undefined, settled(5), false), "read");
  assert.equal(onAnnounce(undefined, settled(5), true), "read");
});

test("aborting a read aborts a response whose body stalls", async () => {
  const { createServer } = await import("node:http");
  const server = createServer((_, res) => {
    res.writeHead(200, { "Content-Type": "application/json" });
    res.write("{");
  });
  await new Promise<void>((done) => server.listen(0, "127.0.0.1", done));
  const { port } = server.address() as { port: number };
  try {
    const abort = new AbortController();
    const r = await fetch(`http://127.0.0.1:${port}/`, { signal: abort.signal });
    const body = r.json();
    abort.abort();
    await assert.rejects(body, { name: "AbortError" });
  } finally {
    server.closeAllConnections();
    server.close();
  }
});

const answer = { repo: "alpha", id: "export", version: 5 };
const alpha = (read: number, idle: string[], error?: string) => ({ name: "alpha", read, goals: [], idle, beads: [], error });
const boardOf = (version: number, settled: boolean, ...repos: ReturnType<typeof alpha>[]) => ({ version, settled, repos });

test("a settled board of the answer's version or a later one shows a goal answer its repo has read", () => {
  assert.equal(goalAnswerShown(answer, boardOf(5, true, alpha(5, ["export"]))), true);
  assert.equal(goalAnswerShown(answer, boardOf(6, true, alpha(6, ["export"]))), true);
  assert.equal(goalAnswerShown(answer, boardOf(4, true, alpha(4, ["export"]))), false);
  assert.equal(goalAnswerShown(answer, boardOf(4, true, alpha(4, []))), false);
  assert.equal(goalAnswerShown(answer, null), false);
});

test("a repo with an error or an older read does not show a goal answer", () => {
  assert.equal(goalAnswerShown(answer, boardOf(5, true, alpha(5, ["export"], "bd: timeout"))), false);
  assert.equal(goalAnswerShown(answer, boardOf(5, true, alpha(4, ["export"]))), false);
  assert.equal(goalAnswerShown(answer, boardOf(5, false, alpha(5, [], "bd: timeout"))), false);
  assert.equal(goalAnswerShown(answer, boardOf(5, false, alpha(4, []))), false);
});

test("an unsettled board shows a goal answer only once the goal has left the idle ones", () => {
  assert.equal(goalAnswerShown(answer, boardOf(5, false, alpha(5, ["export"]))), false);
  assert.equal(goalAnswerShown(answer, boardOf(6, false, alpha(6, ["export"]))), false);
  assert.equal(goalAnswerShown(answer, boardOf(5, false, alpha(5, ["other"]))), true);
});

test("a board without the repo shows its goal answers", () => {
  assert.equal(goalAnswerShown(answer, boardOf(5, false)), true);
  assert.equal(goalAnswerShown(answer, boardOf(4, true)), false);
});
