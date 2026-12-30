// Keep visual development independent of a running dispatcher and its write key.
import { createServer } from "vite";
import type { Bead, Detail, LineRow, Question, View } from "./src/api.ts";

const updated = new Date().toISOString();
const question: Question = {
  id: "q1", ask: "When should the dispatcher retry a failed check?",
  proposal: "Retry only when the failure looks transient.",
  why: "it avoids rerunning checks for a known failure.", pick: "A",
  options: [
    { letter: "A", choice: "Retry once", consequence: "Recover from transient errors without blocking the queue." },
    { letter: "B", choice: "Ask before retrying", consequence: "Every failure waits for your decision." },
  ],
};
const planning: Question[] = [
  {
    id: "scope", ask: "Which repositories should appear?", pick: "A", proposal: "", why: "",
    options: [
      { letter: "A", choice: "Active repositories", consequence: "Keep the list short." },
      { letter: "B", choice: "All repositories", consequence: "Include archived projects." },
    ],
  },
  {
    id: "save", ask: "Remember the filter?", pick: "B", proposal: "", why: "",
    options: [
      { letter: "A", choice: "Keep the last selection", consequence: "New visits start filtered." },
      { letter: "B", choice: "Reset on reload", consequence: "New visits show all activity." },
    ],
  },
];
const bead = (id: string, title: string, column: string, fields: Partial<Bead> = {}): Bead =>
  ({ id, title, column, updated, type: "task", priority: 2, seen: "preview", ...fields });
const pull = (id: string, title: string, pr: number, status: Partial<LineRow>): LineRow => ({
  id, title, pr, approved: true, main: "current", ci: "pass", next: "merge",
  url: `https://github.com/example/atlas/pull/${pr}`, ...status,
});
const first = pull("atlas-121", "Index recently viewed projects", 274, { ci: "running", next: "ci" });
const second = pull("atlas-148", "Save pinned searches", 275, { main: "behind", next: "behind" });
const outside = pull("atlas-21a", "Refresh project names after an import", 276, {
  ci: "mainRed", next: "outside", reason: "The same integration check is failing on main.",
});
const sample = { runs: 1, seconds: 273, usd: 1.76, estimated: 1.76, unknown: 0, inferred: 1, missing: 0,
  input: 90000, output: 100000, cache_read: 300000, cache_write: 220000, changes: 0, reworkUSD: 0 };
const totals = { ...sample, runs: 2, seconds: 541, usd: 4.12, input: 252000, output: 170000, changes: 1, reworkUSD: 2.36 };
const other = { ...sample, seconds: 268, usd: 2.36, estimated: 0, cost_usd: 2.36, inferred: 0, input: 162000, output: 70000,
  cache_read: 0, cache_write: 0, changes: 1, reworkUSD: 2.36 };
const summary = {
  total: totals, outcomes: { merged: 1, escalated: 1, escapes: 0, reviewed: 1, accepted: 0 },
  stages: [{ ...other, label: "changes" }, { ...sample, label: "review" }],
  models: [{ ...other, label: "claude:claude-opus-5-6" }, { ...sample, label: "codex:gpt-6.2-sol" }],
  days: [{ ...totals, label: updated.slice(0, 10) }],
};
const view: View = {
  revision: 1, version: 1, settled: true, columns: [],
  repos: [
    {
      name: "factory", read: 1, idle: [], usage: { week: summary, all: summary },
      goals: [{ id: "reliability", goal: "Keep the queue moving" }, { id: "observability", goal: "Make each run easy to trace" }],
      beads: [
        bead("factory-k29", "Handle intermittent CI failures", "needs-you", {
          type: "bug", priority: 1, goal: "reliability", needs: true, waiting: true, usage: sample,
          question, signal: "Answer needed", tone: "alarm",
          source: "follow-up", sourceMeans: "Filed off another bead’s work.",
          from: { id: "factory-n21", title: "Handle interrupted reviews" },
          fromPR: "https://github.com/example/factory/pull/97", fromPRSource: "origin", fromOriginRead: true,
        }),
        bead("factory-5mf", "Clean up worktrees after merge", "needs-you", {
          ready: true, needs: true, meetsBar: true, toApprove: ["Remove local worktrees after their branches merge"],
          signal: "Approve · 1 risk", tone: "act", canLater: true,
        }),
        bead("factory-dd6", "Show the last successful run for each repo", "building", {
          type: "feature", goal: "observability", signal: "In review", stage: "review", rounds: 1,
          source: "planned", sourceMeans: "Planned with the lead through the planner.",
          pr: "https://github.com/example/factory/pull/102",
        }),
        bead("factory-b24", "Keep the build cache between runs", "building", { signal: "Implementing", stage: "build" }),
        bead("factory-mr4", "Stop duplicate build notifications", "queued", {
          type: "bug", priority: 1, place: 1, source: "by hand", sourceMeans: "Made directly with bd by a person.",
        }),
        bead("factory-x17", "Include run duration in the digest", "queued", { goal: "observability" }),
        bead("factory-98p", "Report cache hits in the run log", "shaping", { canQueue: true, shapeFirst: true }),
        bead("factory-1dc", "Group related changes in the changelog", "later", { staleLater: true, signal: "Not now · 2+ weeks" }),
        bead("factory-n21", "Handle interrupted reviews", "done", { type: "bug" }),
      ],
    },
    {
      name: "console", read: 1, goals: [], idle: [],
      beads: [
        bead("console-4ew", "Filter the activity feed by repository", "needs-you", {
          type: "feature", needs: true, signal: "2 questions", tone: "ask", questions: planning.length,
          source: "planned", sourceMeans: "Planned with the lead through the planner.",
        }),
        bead("console-c25", "Restore the selected tab on reload", "building", {
          type: "bug", signal: "In CI", stage: "ci", pr: "https://github.com/example/console/pull/58",
        }),
        bead("console-ha2", "Add keyboard shortcuts for navigation", "shaping"),
        bead("console-g24", "Link commits to pull requests", "done"),
      ],
    },
    {
      name: "atlas", read: 1, goals: [], idle: [],
      line: { v: 1, time: updated, autoMerge: true, mergeQueue: false, line: [first, second], outside: [outside] },
      beads: [
        ...[first, second, outside].map((row) => bead(row.id, row.title, "building", {
          pr: row.url, stage: "merge", atMerge: true, signal: "Merging",
          source: "planned", sourceMeans: "Planned with the lead through the planner.",
        })),
        bead("atlas-181", "Add recents to quick search", "queued", {
          source: "follow-up", sourceMeans: "Filed off another bead’s work.",
          from: { id: first.id, title: first.title }, fromPR: first.url, fromPRSource: "origin", fromOriginRead: true,
        }),
        bead("atlas-189", "Rank projects by last visit", "queued"),
        bead("atlas-195", "Show a personalized start page", "shaping"),
      ],
    },
  ],
};

function blocks(from: string, to: string) {
  const all = view.repos.flatMap((r) => r.beads);
  const a = all.find((b) => b.id === from)!;
  const b = all.find((b) => b.id === to)!;
  (a.unlocks ??= []).push({ id: b.id, title: b.title });
  (b.waitsOn ??= []).push({ id: a.id, title: a.title });
}
blocks("factory-k29", "factory-x17");
blocks("factory-b24", "factory-98p");
blocks(first.id, "atlas-181");
blocks(first.id, "atlas-189");
blocks(second.id, "atlas-181");
blocks("atlas-181", "atlas-195");
blocks("atlas-189", "atlas-195");

const server = await createServer({
  plugins: [{
    name: "board-preview",
    configureServer({ middlewares }) {
      middlewares.use("/api", (req, res) => {
        const { pathname, searchParams } = new URL(req.url ?? "/", "http://localhost");
        if (pathname === "/events") {
          res.writeHead(200, { "Content-Type": "text/event-stream" });
          res.write(": preview\n\n");
          return;
        }
        res.setHeader("Content-Type", "application/json");
        if (pathname === "/board") {
          for (const repo of view.repos) if (repo.line) repo.line.time = new Date().toISOString();
          return res.end(JSON.stringify(view));
        }
        if (pathname === "/bead/comments") return res.end(JSON.stringify([{ time: updated, what: "Filed" }]));
        if (pathname === "/bead") {
          const repo = view.repos.find((r) => r.name === searchParams.get("repo"));
          const item = repo?.beads.find((b) => b.id === searchParams.get("id"));
          if (!item) return res.writeHead(404).end(JSON.stringify({ error: "Unknown preview bead" }));
          const { parent, ...fields } = item;
          const detail: Detail = {
            ...fields, hash: item.seen,
            runs: item.usage ? [{ id: "preview", stage: "review", time: updated, outcome: "escalated", total: sample,
              models: [{ ...sample, model: "codex:gpt-6.2-sol", inferred: true, estimated_usd: sample.usd }] }] : undefined,
            planning: item.questions ? planning : undefined,
            description: item.question ? "A network error can stall the entire merge queue." : undefined,
          };
          return res.end(JSON.stringify(detail));
        }
        res.writeHead(405).end(JSON.stringify({ error: "The preview is read-only." }));
      });
    },
  }],
});
await server.listen();
console.log(`Read-only board preview: ${server.resolvedUrls?.local[0]}#key=preview`);
