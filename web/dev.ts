// Keep visual development independent of a running dispatcher and its write key.
import { createServer } from "vite";
import type { Bead, Detail, Question, View } from "./src/api.ts";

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
const blocker = { id: "factory-b24", title: "Keep the build cache between runs" };
const blocked = { id: "factory-98p", title: "Report cache hits in the run log" };
const view: View = {
  revision: 1, version: 1, settled: true, columns: [],
  repos: [
    {
      name: "factory", read: 1, idle: [],
      goals: [{ id: "reliability", goal: "Keep the queue moving" }, { id: "observability", goal: "Make each run easy to trace" }],
      beads: [
        bead("factory-k29", "Handle intermittent CI failures", "needs-you", {
          type: "bug", priority: 1, goal: "reliability", needs: true, waiting: true,
          question, signal: "Answer needed", tone: "alarm",
        }),
        bead("factory-5mf", "Clean up worktrees after merge", "needs-you", {
          ready: true, needs: true, meetsBar: true, toApprove: ["Remove local worktrees after their branches merge"],
          signal: "Approve · 1 risk", tone: "act", canLater: true,
        }),
        bead("factory-dd6", "Show the last successful run for each repo", "building", {
          type: "feature", goal: "observability", signal: "In review", stage: "review", rounds: 1,
          pr: "https://github.com/example/factory/pull/102",
        }),
        bead(blocker.id, blocker.title, "building", { signal: "Implementing", stage: "build", unlocks: [blocked] }),
        bead("factory-mr4", "Stop duplicate build notifications", "queued", { type: "bug", priority: 1, place: 1 }),
        bead("factory-x17", "Include run duration in the digest", "queued", { place: 2, goal: "observability" }),
        bead(blocked.id, blocked.title, "shaping", { waitsOn: [blocker], canQueue: true, shapeFirst: true }),
        bead("factory-1dc", "Group related changes in the changelog", "later", { staleLater: true, signal: "Not now · 2+ weeks" }),
        bead("factory-n21", "Handle interrupted reviews", "done", { type: "bug" }),
      ],
    },
    {
      name: "console", read: 1, goals: [], idle: [],
      beads: [
        bead("console-4ew", "Filter the activity feed by repository", "needs-you", {
          type: "feature", needs: true, signal: "2 questions", tone: "ask", questions: planning.length,
        }),
        bead("console-c25", "Restore the selected tab on reload", "building", {
          type: "bug", signal: "In CI", stage: "ci", pr: "https://github.com/example/console/pull/58",
        }),
        bead("console-ha2", "Add keyboard shortcuts for navigation", "shaping"),
        bead("console-g24", "Link commits to pull requests", "done"),
      ],
    },
  ],
};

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
        if (pathname === "/board") return res.end(JSON.stringify(view));
        if (pathname === "/bead/comments") return res.end(JSON.stringify([{ time: updated, what: "Filed" }]));
        if (pathname === "/bead") {
          const repo = view.repos.find((r) => r.name === searchParams.get("repo"));
          const item = repo?.beads.find((b) => b.id === searchParams.get("id"));
          if (!item) return res.writeHead(404).end(JSON.stringify({ error: "Unknown preview bead" }));
          const { parent, ...fields } = item;
          const detail: Detail = {
            ...fields, hash: item.seen, planning: item.questions ? planning : undefined,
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
