import type { Bead, Ref } from "./api";

export type Relation = "" | "focus" | "waits" | "unlocks" | "dim";

export function waitsOnText(refs: Ref[] | undefined): { lead: string; more: number } {
  if (!refs?.length) return { lead: "", more: 0 };
  return { lead: `Waits on ${refs[0].title || refs[0].id}`, more: refs.length - 1 };
}

// Within a state, what waits on the lead first (an answer, then
// questions, then a move), then by priority, then by title.
const urgency: Record<string, number> = { alarm: 0, ask: 1, act: 2 };
export function compareBeads(a: Bead, b: Bead): number {
  const u = (x: Bead) => (x.needs ? (urgency[x.tone ?? ""] ?? 3) : 4);
  return u(a) - u(b) || a.priority - b.priority || a.title.localeCompare(b.title, undefined, { numeric: true });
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

// Beads in Later show stale ones first (oldest updated first), then the rest.
export function orderLater<T extends { bead: Bead }>(items: T[]): { stale: T[]; ordered: T[] } {
  const stale = items.filter((it) => it.bead.staleParked).sort((a, b) => a.bead.updated.localeCompare(b.bead.updated));
  const fresh = items.filter((it) => !it.bead.staleParked);
  return { stale, ordered: [...stale, ...fresh] };
}
