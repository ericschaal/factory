import type { Bead, LineRow, LineSnapshot, RepoBeads } from "./api";

type Tone = "ok" | "ask" | "alarm";
type Check = { text: string; tone: Tone };
export type Row = {
  id: string;
  title: string;
  pr: string;
  url: string;
  place?: number;
  checks: Check[];
  next: string;
  action: LineRow["next"];
  reason?: string;
  waitingFor?: LineRow;
  tone: Tone;
};

// A stale snapshot can outlive the dispatcher that wrote it.
export const staleAfterMs = 5 * 60 * 1000;

function checks(r: LineRow): Check[] {
  const main: Check =
    r.main === "current"
      ? { text: "Up to date", tone: "ok" }
      : r.main === "updating"
        ? { text: "Updating branch", tone: "ask" }
        : { text: "Behind main", tone: "ask" };
  const ci: Check =
    r.ci === "pass"
      ? { text: "CI passed", tone: "ok" }
      : r.ci === "running"
        ? { text: "CI running", tone: "ask" }
        : r.ci === "mainRed"
          ? { text: "CI also failing on main", tone: "alarm" }
          : { text: "CI failed", tone: "alarm" };
  return [r.approved ? { text: "Approved", tone: "ok" } : { text: "Not approved", tone: "alarm" }, main, ci];
}

function decision(r: LineRow, head: LineRow | undefined): Pick<Row, "next" | "tone" | "waitingFor"> {
  switch (r.next) {
    case "merge":
      return { next: "Merges next", tone: "ok" };
    case "queue":
      return { next: "Sent to GitHub’s merge queue", tone: "ok" };
    case "update":
      return { next: "Updating from main", tone: "ask" };
    case "restart":
      return { next: "Restarting CI", tone: "ask" };
    case "ready":
      return { next: "Ready for manual merge", tone: "ok" };
    case "ci":
      return { next: "Waiting for CI", tone: "ask" };
    case "behind":
      return { next: head ? `Waiting for #${head.pr}` : "Waiting in line", tone: "ask", waitingFor: head };
    case "held":
      return { next: "Line on hold", tone: "alarm" };
    case "triage":
      return { next: "Investigating failed checks", tone: "alarm" };
    case "lead":
      return { next: "Needs your attention", tone: "alarm" };
    case "outside":
      return { next: r.ci === "mainRed" ? "Waiting for main" : "Waiting outside the line", tone: "alarm" };
    case "wait":
      return { next: r.reason || "Waiting", tone: "ask" };
    default:
      return { next: "In progress", tone: "ask" };
  }
}

export function lineRows(s: LineSnapshot) {
  function row(r: LineRow, place?: number): Row {
    return {
      id: r.id, title: r.title, pr: `#${r.pr}`, url: r.url, place,
      action: r.next, checks: checks(r), reason: r.next === "outside" ? r.reason : undefined,
      ...decision(r, s.line[0]),
    };
  }
  return { line: s.line.map((r, i) => row(r, i + 1)), outside: s.outside.map((r) => row(r)) };
}

export function lineHeader(s: LineSnapshot): string {
  const at = new Date(s.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return [s.autoMerge ? "Auto-merge on" : "Auto-merge off", s.mergeQueue ? "GitHub merge queue" : "", `Updated ${at}`]
    .filter(Boolean)
    .join(" · ");
}

export function staleText(s: LineSnapshot, now: number): string | undefined {
  const age = now - Date.parse(s.time);
  if (!Number.isFinite(age)) return "Unknown update time";
  if (age <= staleAfterMs) return;
  const minutes = Math.floor(age / 60000);
  const time = minutes < 60 ? `${minutes} min` : minutes < 1440 ? `${Math.floor(minutes / 60)} hr` : `${Math.floor(minutes / 1440)} d`;
  return `Last update ${time} ago`;
}

export type MergeInfo = { row?: Row; stale?: string; held: string[] };

export function mergeSignal(info: MergeInfo | undefined): string {
  if (info?.stale) return info.stale;
  if (info?.held.length && (!info.row || info.row.place)) return "Line on hold";
  if (!info?.row) return "Awaiting merge update";
  return info.row.next;
}

// Board reads and dispatcher ticks arrive independently. Keep the original
// order through searches, and never give a new PR its predecessor's place.
export function mergeLine({ name, line: snapshot, beads }: RepoBeads, now: number) {
  const active = beads.filter((b) => b.atMerge);
  if (!active.length) return;
  const { line, outside } = snapshot ? lineRows(snapshot) : { line: [], outside: [] };
  const observed = new Map(active.map((b) => [b.id, b]));
  const samePR = (row: Row) => {
    const b = observed.get(row.id);
    return !!b && (!b.pr || b.pr === row.url);
  };
  const changed = line.some((row) => !samePR(row));
  const stale = snapshot && (staleText(snapshot, now) ?? (changed ? "Awaiting a new merge order" : undefined));
  const held = snapshot?.held ?? [];
  const rows = new Map([...line, ...outside].filter(samePR).map((r) => [r.id, r]));
  const byID = new Map<string, MergeInfo>();
  const pending: Bead[] = [];
  for (const bead of active) {
    const row = rows.get(bead.id);
    if (!row) pending.push(bead);
    byID.set(bead.id, { row, stale, held });
  }
  const head = line[0];
  const current = stale || held.length ? [] : line;
  const attention = current.filter((row) => row.action === "ready" || row.action === "lead");
  const behind = current.filter((row) => row.waitingFor);
  const summary = stale ?? (held.length ? "Line on hold"
    : head && byID.get(head.id)?.row ? `${head.pr} · ${mergeSignal(byID.get(head.id))}`
    : !line.length && outside.length ? "No PRs in line"
    : "Awaiting merge update");
  return { repo: name, snapshot, line, outside, pending, byID, stale, held, summary, attention, behind };
}

export type MergeLineData = NonNullable<ReturnType<typeof mergeLine>>;
