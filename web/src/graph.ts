import type { Bead, Goal, Ref, RepoBeads } from "./api";

export const relationLabels = {
  waits: "Needed first",
  unlocks: "Waits on it",
} as const;

export type Relation = "" | keyof typeof relationLabels;

export const columnLabels = {
  "needs-you": "Needs you",
  shaping: "Shaping",
  queued: "Queued",
  building: "Building",
  done: "Done",
  later: "Later",
};

export type BeadLookup = ReadonlyMap<string, Bead>;

export function depState(ref: Ref, beads: BeadLookup | undefined): string {
  const bead = beads?.get(ref.id);
  if (!bead) return "";
  if (bead.column === "building") {
    const stage = buildStages[stageIndex(bead.stage)];
    return stage ? `in ${stage.key === "ci" ? stage.label : stage.label.toLowerCase()}` : columnLabels.building.toLowerCase();
  }
  if (bead.column === "queued" && bead.place && bead.place > 0) {
    return `${columnLabels.queued.toLowerCase()} #${bead.place}`;
  }
  return (Object.entries(columnLabels).find(([key]) => key === bead.column)?.[1] ?? "").toLowerCase();
}

export function dependencyText(ref: Ref, beads: BeadLookup | undefined): string {
  const title = ref.title || ref.id;
  const state = depState(ref, beads);
  return state ? `${title} · ${state}` : title;
}

export function waitsOnText(refs: Ref[] | undefined, beads: BeadLookup | undefined): { lead: string; more: number } {
  if (!refs?.length) return { lead: "", more: 0 };
  return { lead: `Waits on ${dependencyText(refs[0], beads)}`, more: refs.length - 1 };
}

export function waitSentence(refs: Ref[] | undefined, beads: BeadLookup | undefined): string {
  if (!refs?.length) return "";
  const names = refs.map((ref) => {
    const title = ref.title || ref.id;
    const state = depState(ref, beads);
    return state ? `${title} (${state})` : title;
  });
  const start = refs.length === 1 ? "1 bead merges" : `${refs.length} beads merge`;
  return `Starts once ${start}: ${names.join(", ")}`;
}

// Within a state, what waits on the lead first (an answer, then
// questions, then a move), then by priority, then by title.
const urgency: Record<string, number> = { alarm: 0, ask: 1, act: 2 };
export function compareBeads(a: Bead, b: Bead): number {
  const u = (x: Bead) => (x.needs ? (urgency[x.tone ?? ""] ?? 3) : 4);
  return u(a) - u(b) || a.priority - b.priority || a.title.localeCompare(b.title, undefined, { numeric: true });
}

export const buildStages = [
  { key: "build", label: "Build" },
  { key: "ci", label: "CI" },
  { key: "review", label: "Review" },
  { key: "merge", label: "Merge" },
] as const;

export function stageIndex(stage: Bead["stage"]): number {
  if (!stage) return -1;
  return buildStages.findIndex((s) => s.key === stage);
}

export function stageTracker({ stage, rework = "", rounds = 0 }: Pick<Bead, "stage" | "rework" | "rounds">) {
  const index = stageIndex(stage);
  if (index < 0) return null;

  const steps = buildStages.map((step, i) => ({ ...step, done: i < index, current: i === index }));
  const reviewed = index >= stageIndex("review");
  const dots = reviewed ? [...Array<string>(rounds).fill("changes"), "current"] : [];
  const passed = steps.filter((step) => step.done).map((step) => step.label);
  let label: string = steps[index].label;
  if (reviewed) label += `, round ${rounds + 1}`;
  if (rework) {
    const activity = rework.replace(/^Round \d+ · /, "");
    label += `: ${activity.replace(/^[A-Z][a-z]/, (letter) => letter.toLowerCase())}`;
  }
  label += ".";
  if (passed.length) label += ` ${new Intl.ListFormat("en").format(passed)} passed.`;
  return { steps, dots, rework, label };
}

export type Tracker = NonNullable<ReturnType<typeof stageTracker>>;

// Building beads furthest along first (merge -> review -> ci -> build), then compareBeads.
export function compareBuilding(a: Bead, b: Bead): number {
  return stageIndex(b.stage) - stageIndex(a.stage) || compareBeads(a, b);
}

// Queued beads in start order (API 1-based place), then compareBeads.
export function compareQueued(a: Bead, b: Bead): number {
  const pa = a.place && a.place > 0 ? a.place : Number.MAX_SAFE_INTEGER;
  const pb = b.place && b.place > 0 ? b.place : Number.MAX_SAFE_INTEGER;
  return pa - pb || compareBeads(a, b);
}

export function relationOf(target: { repo: string; id: string }, active: { repo: string; bead: Bead } | null): Relation {
  if (!active || target.repo !== active.repo || target.id === active.bead.id) return "";
  if (active.bead.waitsOn?.some((r) => r.id === target.id)) return "waits";
  if (active.bead.unlocks?.some((r) => r.id === target.id)) return "unlocks";
  return "";
}

// Beads in Later show stale ones first (oldest updated first), then the rest.
export function orderLater<T extends { bead: Bead }>(items: T[]): { stale: T[]; ordered: T[] } {
  const stale = items.filter((it) => it.bead.staleLater).sort((a, b) => a.bead.updated.localeCompare(b.bead.updated));
  const fresh = items.filter((it) => !it.bead.staleLater);
  return { stale, ordered: [...stale, ...fresh] };
}

export type StripCounts = {
  shaping: number;
  queued: number;
  building: number;
  done: number;
  later: number;
};

// Counts of beads in each state shown on the pipeline strip.
export function stripCounts(beads: readonly Bead[]): StripCounts {
  const counts: StripCounts = { shaping: 0, queued: 0, building: 0, done: 0, later: 0 };
  for (const b of beads) {
    if (b.column === "shaping") counts.shaping++;
    else if (b.column === "queued") counts.queued++;
    else if (b.column === "building") counts.building++;
    else if (b.column === "done") counts.done++;
    else if (b.column === "later") counts.later++;
  }
  return counts;
}

export type WaitGroup<T> = {
  key: string;
  repo: string;
  blocker: Ref;
  items: T[];
};

export type ShapingGroups<T> = {
  beads: T[];
  groups: WaitGroup<T>[];
};

// Shaping beads: unblocked beads and sole waiters stay as cards (unblocked first);
// two or more beads waiting on the same open bead in the same repo fold into one group.
// A bead waiting on several goes under the one most of the items wait on, ties to the earliest listed.
export function groupShaping<T extends { repo: string; bead: Bead }>(items: readonly T[]): ShapingGroups<T> {
  const waiters = new Map<string, number>();
  for (const it of items) {
    for (const ref of it.bead.waitsOn ?? []) {
      const key = `${it.repo}/${ref.id}`;
      waiters.set(key, (waiters.get(key) ?? 0) + 1);
    }
  }
  const unblocked: T[] = [];
  const byBlocker = new Map<string, WaitGroup<T>>();
  for (const it of items) {
    let blocker: Ref | undefined;
    let most = 0;
    for (const ref of it.bead.waitsOn ?? []) {
      const n = waiters.get(`${it.repo}/${ref.id}`) ?? 0;
      if (n > most) {
        blocker = ref;
        most = n;
      }
    }
    if (!blocker) {
      unblocked.push(it);
      continue;
    }
    const key = `${it.repo}/${blocker.id}`;
    let g = byBlocker.get(key);
    if (!g) {
      g = { key, repo: it.repo, blocker, items: [] };
      byBlocker.set(key, g);
    }
    g.items.push(it);
  }
  const singletons: T[] = [];
  const groups: WaitGroup<T>[] = [];
  for (const g of byBlocker.values()) {
    if (g.items.length < 2) {
      singletons.push(...g.items);
    } else {
      g.items.sort((a, b) => compareBeads(a.bead, b.bead));
      groups.push(g);
    }
  }
  unblocked.sort((a, b) => compareBeads(a.bead, b.bead));
  singletons.sort((a, b) => compareBeads(a.bead, b.bead));
  groups.sort(
    (a, b) =>
      b.items.length - a.items.length ||
      (a.blocker.title || a.blocker.id).localeCompare(b.blocker.title || b.blocker.id, undefined, { numeric: true }),
  );
  return { beads: [...unblocked, ...singletons], groups };
}

export function waitGroupRelation<T extends { repo: string; bead: Bead }>(
  group: WaitGroup<T>,
  active: { repo: string; bead: Bead } | null,
): Relation {
  if (!active || group.repo !== active.repo) return "";
  if (group.blocker.id === active.bead.id) return "unlocks";
  if (group.items.some((it) => it.bead.id === active.bead.id)) return "waits";
  const rels = group.items.map((it) => relationOf({ repo: it.repo, id: it.bead.id }, active));
  if (rels.includes("unlocks")) return "unlocks";
  if (rels.includes("waits")) return "waits";
  return "";
}

export type NextUp<T> = { kind: "merge" | "start"; item: T };

// The bead closest to landing: furthest along in Building, or first to start in Queued.
export function nextToLand<T extends { bead: Bead }>(building: readonly T[], queued: readonly T[]): NextUp<T> | null {
  if (building.length) {
    const ordered = [...building].sort((a, b) => compareBuilding(a.bead, b.bead));
    return { kind: "merge", item: ordered[0] };
  }
  if (queued.length) {
    const ordered = [...queued].sort((a, b) => compareQueued(a.bead, b.bead));
    return { kind: "start", item: ordered[0] };
  }
  return null;
}

// Goals for the header: the selected repo's goals (focus first), or none when
// several repos are shown together.
export function selectedGoals(repos: readonly RepoBeads[], selected: string): Goal[] {
  const shown = repos.filter((r) => selected === "all" || r.name === selected);
  return shown.length === 1 ? shown[0].goals : [];
}

export type ChainStep = { id: string; title: string; state: string };

export type Chain = { up: ChainStep[]; self: ChainStep; down: ChainStep[] };

// The open beads a bead waits on, directly or through others, in the order
// they must merge (each after what it waits on), and the beads that wait on
// it directly. Null when it neither waits on nor unlocks anything. A bead
// that is not on the board shows by its ref's title and ends its branch.
export function chainOf(bead: Pick<Bead, "id" | "title" | "waitsOn" | "unlocks">, beads: BeadLookup | undefined): Chain | null {
  const self = beads?.get(bead.id) ?? bead;
  const waitsOn = self.waitsOn ?? [];
  const unlocks = self.unlocks ?? [];
  if (!waitsOn.length && !unlocks.length) return null;
  const step = (ref: Ref): ChainStep => ({ id: ref.id, title: ref.title || ref.id, state: depState(ref, beads) });

  const up: ChainStep[] = [];
  const seen = new Set([self.id]);
  const visit = (ref: Ref) => {
    if (seen.has(ref.id)) return;
    seen.add(ref.id);
    const on = beads?.get(ref.id);
    for (const r of on?.waitsOn ?? []) visit(r);
    up.push(step(on ?? ref));
  };
  waitsOn.forEach(visit);
  const down = unlocks.filter((r) => !seen.has(r.id)).map(step);
  return { up, self: step(self), down };
}

export type Folded<T> = { step: T } | { more: T[] };

// A chain longer than max steps keeps its ends and the given step, and folds
// the rest of the middle into runs.
export function foldChain<T>(steps: readonly T[], keep: T, max = 8): Folded<T>[] {
  if (steps.length <= max) return steps.map((step) => ({ step }));
  const ends = Math.floor((max - 2) / 2);
  const out: Folded<T>[] = [];
  let run: T[] = [];
  steps.forEach((step, i) => {
    if (i < ends || i >= steps.length - ends || step === keep) {
      if (run.length) out.push({ more: run });
      run = [];
      out.push({ step });
    } else run.push(step);
  });
  return out;
}
