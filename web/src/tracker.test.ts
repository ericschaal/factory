import { test } from "node:test";
import assert from "node:assert/strict";
import type { Bead } from "./api.ts";
import { stageTracker } from "./graph.ts";

const cases: {
  name: string;
  input: Pick<Bead, "stage" | "signal" | "rounds">;
  done: string[];
  round: number | null;
  label: string;
}[] = [
  { name: "first build", input: { stage: "build" }, done: [], round: null, label: "Build." },
  { name: "first pass in CI", input: { stage: "ci" }, done: ["build"], round: null, label: "CI. Build passed." },
  {
    name: "fixing CI before review",
    input: { stage: "ci", signal: "Fixing CI" },
    done: ["build"],
    round: null,
    label: "CI: fixing CI. Build passed.",
  },
  {
    name: "first review",
    input: { stage: "review" },
    done: ["build", "ci"],
    round: null,
    label: "Review, round 1. Build and CI passed.",
  },
  {
    name: "fixing three items",
    input: { stage: "build", signal: "Fixing 3 items", rounds: 1 },
    done: [],
    round: 2,
    label: "Build, round 2: fixing 3 items.",
  },
  {
    name: "round two in CI",
    input: { stage: "ci", signal: "In CI", rounds: 1 },
    done: ["build"],
    round: 2,
    label: "CI, round 2: in CI. Build passed.",
  },
  {
    name: "next review",
    input: { stage: "review", signal: "In review", rounds: 2 },
    done: ["build", "ci"],
    round: 3,
    label: "Review, round 3: in review. Build and CI passed.",
  },
  {
    name: "updating after approval",
    input: { stage: "merge", signal: "Updating branch", rounds: 1 },
    done: ["build", "ci", "review"],
    round: 2,
    label: "Merge, round 2: updating branch. Build, CI, and Review passed.",
  },
  {
    name: "merging after changes",
    input: { stage: "merge", rounds: 1 },
    done: ["build", "ci", "review"],
    round: 2,
    label: "Merge, round 2. Build, CI, and Review passed.",
  },
];

for (const { name, input, done, round, label } of cases) {
  test(name, () => {
    const tracker = stageTracker(input);
    assert.ok(tracker);
    assert.deepEqual(tracker.steps.filter((step) => step.current).map((step) => step.key), [input.stage]);
    assert.deepEqual(tracker.steps.filter((step) => step.done).map((step) => step.key), done);
    assert.equal(tracker.round, round);
    assert.equal(tracker.label, label);
  });
}
