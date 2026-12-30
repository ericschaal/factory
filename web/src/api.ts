// The board's API (internal/board). The key comes from the link factory
// board printed, in the fragment, and is kept in memory only.

import type { Usage, UsageRun, UsageReport } from "./usage";
import { parse } from "./route";

export type Ref = { id: string; title: string };

export type Bead = {
  usage?: Usage;
  id: string;
  title: string;
  type: string;
  priority: number;
  size?: string;
  column: string;
  risks?: string[];
  waiting?: boolean;
  dropping?: boolean;
  dropFailed?: boolean;
  holder?: string;
  ready?: boolean;
  // It joins the queue on its turn unless it names a risk or adopts a branch.
  shaped?: boolean;
  // The lead said Not now to it: it waits for them to queue it.
  setAside?: boolean;
  meetsBar?: boolean;
  toApprove?: string[];
  // Risks it names that need no yes: its goal's own words ask for them.
  covered?: { risk: string; goal: string; quote: string }[];
  // The lead may Queue it now, or say Not now.
  canQueue?: boolean;
  // Queue it sends it to be shaped first: it joins the queue once shaped.
  shapeFirst?: boolean;
  canLater?: boolean;
  seen?: string;
  notWhy?: string;
  staleLater?: boolean;
  parent?: string;
  epic?: string;
  questions?: number;
  planQuestion?: Omit<Question, "id">;
  replanning?: boolean;
  replanFailed?: string;
  // One word or two on where it stands, and whether the lead must act.
  signal?: string;
  tone?: "act" | "ask" | "alarm" | "quiet";
  needs?: boolean;
  // Whose turn a Backlog bead is.
  owner?: "later" | "planner" | "lead" | "ready";
  source?: string;
  sourceMeans?: string;
  from?: Ref;
  fromPR?: string;
  fromPRNumber?: string;
  fromPRSource?: "description" | "origin";
  fromDescriptionUnread?: boolean;
  fromOriginRead?: boolean;
  waitsOn?: Ref[];
  unlocks?: Ref[];
  updated: string;
  // The brief's goal it serves, by id.
  goal?: string;
  // Refinement rated it urgent.
  urgent?: boolean;
  // A Queued bead's place in the order it starts, from 1.
  place?: number;
  // A Building bead's stage.
  stage?: "build" | "ci" | "review" | "merge";
  // In the merge line.
  atMerge?: boolean;
  rework?: string;
  rounds?: number;
  items?: number;
  // What it asks while it waits for the lead's answer.
  question?: Question;
  pr?: string;
};

export type Option = { letter: string; choice: string; consequence: string; waits?: boolean; then?: "park" | "close" };
export type Question = { id: string; ask: string; proposal: string; why: string; pick: string; options: Option[] };
export type Entry = { time: string; who?: string; what: string; detail?: string; link?: string };
export type Detail = Omit<Bead, "parent"> & {
  description?: string;
  acceptance?: string;
  design?: string;
  parent?: Ref;
  children?: Ref[];
  planning?: Question[];
  answers?: string;
  notReplannable?: string;
  plannerSince?: string;
  // The planner has asked all its rounds: only an answer that sets the bead for
  // later or closes it goes through.
  lastRound?: boolean;
  hash?: string;
  // Only a board read with a greater version can replace these links.
  read?: number;
  history?: Entry[];
  runs?: UsageRun[];
};

export type LeadAnswer = { choice: string; text: string };

export type Goal = { id: string; goal: string };
// goals are the repo's brief's, the focus first; idle are the ids of those whose
// work has all closed, none for a week, which the lead is asked about.
export type RepoBeads = { usage?: UsageReport; name: string; read: number; goals: Goal[]; idle: string[]; beads: Bead[]; line?: LineSnapshot; error?: string };

// The merge line as the dispatcher last decided it (pipeline.LineSnapshot).
export type LineRow = {
  id: string;
  title: string;
  pr: number;
  url: string;
  approved: boolean;
  main: "current" | "behind" | "updating";
  ci: "pass" | "running" | "fail" | "mainRed";
  next: "merge" | "queue" | "update" | "restart" | "ready" | "ci" | "wait" | "behind" | "held" | "triage" | "lead" | "outside" | "other";
  reason?: string;
};
export type LineSnapshot = {
  v: number;
  time: string;
  autoMerge: boolean;
  mergeQueue: boolean;
  held?: string[];
  line: LineRow[];
  outside: LineRow[];
};
export type View = { revision: number; version: number; settled: boolean; columns: string[]; repos: RepoBeads[] };
export type DropTarget = { repo: string; id: string; seen: string };
// version is the board's version from which it shows the move.
export type Result = { version?: number; message?: string; error?: string; stale?: boolean; dropped?: string[]; skipped?: string[]; failed?: string[] };

export const key = parse(location.hash).key;

// signal aborts the read, its body included.
export async function board(signal?: AbortSignal): Promise<View> {
  const r = await fetch("/api/board", { headers: { "X-Factory-Key": key }, signal });
  if (!r.ok) throw new Error(`${r.status} ${(await r.text()).trim()}`);
  return r.json();
}

export const bead = (repo: string, id: string, signal: AbortSignal) => readBead<Detail>("/api/bead", repo, id, signal);
export const comments = (repo: string, id: string, signal: AbortSignal) => readBead<Entry[]>("/api/bead/comments", repo, id, signal);

async function readBead<T>(path: string, repo: string, id: string, signal: AbortSignal): Promise<T> {
  const q = new URLSearchParams({ repo, id });
  const r = await fetch(`${path}?${q}`, { headers: { "X-Factory-Key": key }, signal });
  if (!r.ok) {
    let msg = `${r.status} ${r.statusText}`;
    try {
      msg = (await r.json()).error ?? msg;
    } catch {}
    throw new Error(msg);
  }
  return r.json();
}

async function move(path: string, body: object): Promise<Result> {
  const r = await fetch(path, {
    method: "POST",
    headers: { "X-Factory-Key": key, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  try {
    return await r.json();
  } catch {
    return { error: `${r.status} ${r.statusText}` };
  }
}

// Queue it, Approve and Not now name the bead by its content as the lead saw
// it: the board entry's seen, or the panel's read's hash.
export const queue = (repo: string, id: string, seen: string) => move("/api/queue", { repo, id, seen });
export const approve = (repo: string, id: string, seen: string) => move("/api/approve", { repo, id, seen });
export const drop = (repo: string, b: Bead | Detail) => move("/api/drop", { repo, id: b.id });
export const dropMany = (beads: DropTarget[]) => move("/api/drop-many", { beads });
export const answer = (repo: string, id: string, question: string, choice: string, text = "") =>
  move("/api/answer", { repo, id, question, choice, text });
export const replan = (repo: string, d: Pick<Detail, "id" | "hash">, answers: LeadAnswer[], note: string) =>
  move("/api/replan", { repo, id: d.id, seen: d.hash, answers, note });
export const takeBack = (repo: string, id: string) => move("/api/takeback", { repo, id });
export const later = (repo: string, id: string, seen: string) => move("/api/later", { repo, id, seen });
// Done removes an idle goal from the brief; Not yet asks again in a week.
export const answerGoal = (repo: string, id: string, done: boolean) => move("/api/goal", { repo, id, done });
