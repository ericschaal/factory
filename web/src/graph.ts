import type { Bead, Ref, RepoBeads } from "./api";

export type Relation = "" | "focus" | "waits" | "unlocks" | "dim";

export function waitsOnText(refs: Ref[] | undefined): { lead: string; more: number } {
  if (!refs?.length) return { lead: "", more: 0 };
  return { lead: `Waits on ${refs[0].title || refs[0].id}`, more: refs.length - 1 };
}

export function compareRank(a: Bead, b: Bead): number {
  const ar = a.rank || 0;
  const br = b.rank || 0;
  if (ar === br) return 0;
  if (!ar) return 1;
  if (!br) return -1;
  return ar - br;
}

// One Backlog card gets "Next" when any bead is selectable, and none otherwise,
// following the server's board-wide Rank.
export function nextKey(repos: RepoBeads[], columnOf: (repo: string, b: Bead) => string): string {
  let best: { repo: string; bead: Bead } | null = null;
  for (const r of repos) {
    for (const b of r.beads) {
      if (columnOf(r.name, b) !== "backlog" || !b.selectable) continue;
      if (!best || compareRank(b, best.bead) < 0) best = { repo: r.name, bead: b };
    }
  }
  return best ? `${best.repo}/${best.bead.id}` : "";
}

export function relationOf(target: { repo: string; id: string }, active: { repo: string; bead: Bead } | null): Relation {
  if (!active) return "";
  const waits = active.bead.waitsOn ?? [];
  const unlocks = active.bead.unlocks ?? [];
  if (!waits.length && !unlocks.length) return "";
  if (target.repo !== active.repo) return "dim";
  if (target.id === active.bead.id) return "focus";
  if (waits.some((r) => r.id === target.id)) return "waits";
  if (unlocks.some((r) => r.id === target.id)) return "unlocks";
  return "dim";
}

// Parked beads show stale ones first (oldest updated first), then the rest.
export function orderParked<T extends { bead: Bead }>(items: T[]): { stale: T[]; ordered: T[] } {
  const stale = items.filter((it) => it.bead.staleParked).sort((a, b) => a.bead.updated.localeCompare(b.bead.updated));
  const fresh = items.filter((it) => !it.bead.staleParked);
  return { stale, ordered: [...stale, ...fresh] };
}
