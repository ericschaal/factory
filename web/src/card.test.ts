import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead, Question } from "./api.ts";
import { beadSource, cardAct, cardMeta, intro, kind, prLabel, type CardAct } from "./card.ts";

const bead = (over: Partial<Bead> = {}): Bead => ({
  id: "b-1",
  title: "One",
  type: "task",
  priority: 2,
  column: "needs-you",
  seen: "h1",
  updated: "2026-12-08T10:00:00Z",
  ...over,
});
const question: Question = {
  id: "q1",
  ask: "Which?",
  proposal: "Take A",
  why: "it is smaller",
  pick: "A",
  options: [
    { letter: "A", choice: "A", consequence: "small" },
    { letter: "B", choice: "B", consequence: "big" },
  ],
};

test("cardAct", async (t) => {
  const cases: [string, Bead, CardAct][] = [
    ["risks to approve", bead({ ready: true, meetsBar: true, toApprove: ["push to main"] }), { kind: "approve", risks: ["push to main"] }],
    ["one question", bead({ waiting: true, question }), { kind: "answer", question }],
    ["one planner question", bead({ questions: 1, planQuestion: question }), { kind: "replan", question }],
    ["several planner questions", bead({ questions: 3 }), { kind: "open", label: "Answer 3 questions" }],
    ["one planner question, not on the board", bead({ questions: 1 }), { kind: "open", label: "Answer question" }],
    ["waits for words, no question", bead({ waiting: true }), { kind: "open", label: "Answer" }],
    ["question wins over risks", bead({ waiting: true, question, meetsBar: true, toApprove: ["x"] }), { kind: "answer", question }],
    ["answered, with the planner", bead({ replanning: true, questions: 2 }), { kind: "none" }],
    ["replan failed", bead({ replanFailed: "boom" }), { kind: "open", label: "See why" }],
    ["adopts a branch", bead({ ready: true, meetsBar: true, canQueue: true, canLater: true }), { kind: "queue", later: true }],
    ["adopts a branch, no Not now", bead({ ready: true, meetsBar: true, canQueue: true }), { kind: "queue", later: false }],
    ["spec falls short", bead({ ready: true, notWhy: "no criteria" }), { kind: "open", label: "Open" }],
    ["risks but not seen", bead({ seen: undefined, meetsBar: true, toApprove: ["x"] }), { kind: "open", label: "Open" }],
    ["being dropped", bead({ dropping: true, waiting: true, question }), { kind: "none" }],
    ["not in Needs you", bead({ column: "later", canQueue: true }), { kind: "none" }],
  ];
  for (const [name, b, want] of cases) {
    await t.test(name, () => assert.deepEqual(cardAct(b), want));
  }
});

test("intro", async (t) => {
  const cases: [string, string, ReturnType<typeof intro>][] = [
    ["both lines", "You get: a card.\nWatch out: nothing notable.\n\nDetail.", { get: "a card.", watch: "nothing notable." }],
    ["only You get", "You get: a card.\n\nDetail.", { get: "a card.", watch: undefined }],
    ["neither: first paragraph", "First part\nstill first.\n\nSecond.", { lead: "First part\nstill first." }],
    ["empty", "  ", {}],
  ];
  for (const [name, d, want] of cases) {
    await t.test(name, () => assert.deepEqual(intro(d), want));
  }
});

test("prLabel", async (t) => {
  const cases: [string, string, string | undefined][] = [
    ["PR URL", "https://github.com/acme/factory/pull/352", "#352"],
    ["URL with a fragment", "https://github.com/acme/factory/pull/352#discussion", "#352"],
    ["issue URL", "https://github.com/acme/factory/issues/352", undefined],
    ["invalid URL", "/pull/352", undefined],
  ];
  for (const [name, url, want] of cases) {
    await t.test(name, () => assert.equal(prLabel(url), want));
  }
});

test("kind", async (t) => {
  const cases: [string, ReturnType<typeof kind>][] = [
    ["bug", "Fix"],
    ["feature", "Feature"],
    ["task", "Improve"],
    ["chore", "Improve"],
    ["epic", undefined],
  ];
  for (const [type, want] of cases) {
    await t.test(type, () => assert.equal(kind(type), want));
  }
});

test("cardMeta", async (t) => {
  const cases: [string, Bead, { text: string; urgent: boolean }][] = [
    ["a bug", bead({ type: "bug", priority: 3 }), { text: "P3 · Fix", urgent: false }],
    ["a task serving a goal", bead({ goal: "faster-builds" }), { text: "P2 · Improve · faster-builds", urgent: false }],
    ["an epic", bead({ type: "epic", goal: "faster-builds" }), { text: "P2 · faster-builds", urgent: false }],
    ["an urgent bug", bead({ type: "bug", priority: 1, urgent: true }), { text: "P1 · Fix", urgent: true }],
    ["an urgent bug, done", bead({ type: "bug", priority: 1, urgent: true, column: "done" }), { text: "P1 · Fix", urgent: true }],
  ];
  for (const [name, b, want] of cases) {
    await t.test(name, () => assert.deepEqual(cardMeta(b), want));
  }
});

test("beadSource uses the server tag and builds the shared origin line", () => {
  const planned = bead({ source: "planned", sourceMeans: "Planned with the lead through the planner." });
  assert.deepEqual(beadSource(planned), {
    tag: "planned",
    line: planned.sourceMeans,
    parts: [{ text: planned.sourceMeans }],
  });

  const fromPR = "https://github.com/acme/project/pull/349";
  const followUp = bead({
    source: "follow-up",
    sourceMeans: "Filed off another bead’s work.",
    from: { id: "b-origin", title: "Original work" },
    fromPR,
  });
  assert.deepEqual(beadSource(followUp), {
    tag: "follow-up",
    line: "Filed off another bead’s work. From #349 (b-origin).",
    parts: [
      { text: followUp.sourceMeans },
      { text: " From " },
      { text: "#349", href: fromPR },
      { text: " (" },
      { text: "b-origin", bead: "b-origin", title: "Original work" },
      { text: ")" },
      { text: "." },
    ],
  });
  assert.deepEqual(beadSource({ ...followUp, fromPR: "#349" })?.parts[2], { text: "#349" });
  assert.equal(beadSource(bead()), undefined);
});
