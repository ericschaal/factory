import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead } from "./api.ts";
import { stageTracker } from "./graph.ts";

const cases: {
  name: string;
  input: Pick<Bead, "stage" | "rework" | "rounds">;
  done: string[];
  dots: string[];
  label: string;
}[] = [
  { name: "first build", input: { stage: "build" }, done: [], dots: [], label: "Build." },
  { name: "first pass in CI", input: { stage: "ci" }, done: ["build"], dots: [], label: "CI. Build passed." },
  {
    name: "fixing CI before review",
    input: { stage: "ci", rework: "Fixing CI" },
    done: ["build"],
    dots: [],
    label: "CI: fixing CI. Build passed.",
  },
  {
    name: "first review",
    input: { stage: "review" },
    done: ["build", "ci"],
    dots: ["current"],
    label: "Review, round 1. Build and CI passed.",
  },
  {
    name: "fixing three items",
    input: { stage: "review", rework: "Fixing 3 items", rounds: 1 },
    done: ["build", "ci"],
    dots: ["changes", "current"],
    label: "Review, round 2: fixing 3 items. Build and CI passed.",
  },
  {
    name: "round two in CI",
    input: { stage: "review", rework: "Round 2 · CI", rounds: 1 },
    done: ["build", "ci"],
    dots: ["changes", "current"],
    label: "Review, round 2: CI. Build and CI passed.",
  },
  {
    name: "next review",
    input: { stage: "review", rework: "Round 3 · Reviewing", rounds: 2 },
    done: ["build", "ci"],
    dots: ["changes", "changes", "current"],
    label: "Review, round 3: reviewing. Build and CI passed.",
  },
  {
    name: "updating after approval",
    input: { stage: "merge", rework: "Updating branch", rounds: 1 },
    done: ["build", "ci", "review"],
    dots: ["changes", "current"],
    label: "Merge, round 2: updating branch. Build, CI, and Review passed.",
  },
  {
    name: "merging after changes",
    input: { stage: "merge", rounds: 1 },
    done: ["build", "ci", "review"],
    dots: ["changes", "current"],
    label: "Merge, round 2. Build, CI, and Review passed.",
  },
];

for (const { name, input, done, dots, label } of cases) {
  test(name, () => {
    const tracker = stageTracker(input);
    assert.ok(tracker);
    assert.deepEqual(tracker.steps.filter((step) => step.current).map((step) => step.key), [input.stage]);
    assert.deepEqual(tracker.steps.filter((step) => step.done).map((step) => step.key), done);
    assert.deepEqual(tracker.dots, dots);
    assert.equal(tracker.rework, input.rework ?? "");
    assert.equal(tracker.label, label);
  });
}
