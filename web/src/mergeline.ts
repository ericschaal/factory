import type { Bead, LineRow, LineSnapshot } from "./api";

export type Tone = "ok" | "ask" | "alarm";
export type Chip = { text: string; tone: Tone };
export type Row = { id: string; title: string; pr: string; url: string; chips: Chip[]; next: string };

// A snapshot older than this greys the block: the dispatcher may not be running.
export const staleAfterMs = 5 * 60 * 1000;

function chips(r: LineRow): Chip[] {
  const main: Chip =
    r.main === "current"
      ? { text: "✓ up to date", tone: "ok" }
      : r.main === "updating"
        ? { text: "updating from main", tone: "ask" }
        : { text: "behind main", tone: "ask" };
  const ci: Chip =
    r.ci === "pass"
      ? { text: "CI passed", tone: "ok" }
      : r.ci === "running"
        ? { text: "CI running", tone: "ask" }
        : r.ci === "mainRed"
          ? { text: "red, also red on main", tone: "alarm" }
          : { text: "CI failed", tone: "alarm" };
  return [r.approved ? { text: "✓ approved", tone: "ok" } : { text: "not approved", tone: "alarm" }, main, ci];
}

// nextText is what happens next to r, in a line whose head is head.
function nextText(r: LineRow, head: LineRow | undefined): string {
  switch (r.next) {
    case "merge":
      return "merges next";
    case "queue":
      return "handed to GitHub's merge queue";
    case "update":
      return "updating from main";
    case "restart":
      return "restarting CI";
    case "ready":
      return "ready, merge it yourself";
    case "ci":
      return "CI running";
    case "behind":
      return head ? `waits for #${head.pr}` : "waits";
    case "held":
      return "held";
    case "triage":
      return "CI failed: being triaged";
    case "lead":
      return "waits for you";
    case "outside":
      return r.reason || "waits outside the line";
    case "wait":
      return r.reason || "waits";
    default:
      return "being handled";
  }
}

const row = (r: LineRow, head: LineRow | undefined): Row => ({
  id: r.id,
  title: r.title,
  pr: `#${r.pr}`,
  url: r.url,
  chips: chips(r),
  next: nextText(r, head),
});

// The block's rows: the line in merge order, then those waiting outside it.
export function lineRows(s: LineSnapshot): { line: Row[]; outside: Row[] } {
  const head = s.line[0];
  return { line: s.line.map((r) => row(r, head)), outside: s.outside.map((r) => row(r, undefined)) };
}

// The block's header: whether auto-merge is on, and the snapshot's time.
export function lineHeader(s: LineSnapshot): string {
  const at = new Date(s.time).toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  return [s.autoMerge ? "auto-merge on" : "auto-merge off", s.mergeQueue ? "merge queue" : "", `as of ${at}`]
    .filter(Boolean)
    .join(" · ");
}

// Why a held line waits, or nothing.
export function heldText(s: LineSnapshot): string | undefined {
  return s.held?.length ? `Held: ${s.held.join(", ")} could not be observed` : undefined;
}

// "last seen N min ago" once the snapshot is older than staleAfterMs at now.
export function staleText(s: LineSnapshot, now: number): string | undefined {
  const age = now - Date.parse(s.time);
  return age > staleAfterMs ? `last seen ${Math.floor(age / 60000)} min ago` : undefined;
}

// Whether the repo shows the block: it has beads at the merge stage and a snapshot.
export function showLine(s: LineSnapshot | undefined, beads: Bead[]): s is LineSnapshot {
  return !!s && beads.some((b) => b.column === "building" && b.stage === "merge");
}

// Each bead's place in the line, from 1.
export function linePlaces(s: LineSnapshot | undefined): Map<string, number> {
  return new Map((s?.line ?? []).map((r, i) => [r.id, i + 1]));
}
