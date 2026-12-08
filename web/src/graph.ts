import type { Bead, Ref, RepoBeads } from "./api";

export type Relation = "" | "focus" | "waits" | "unlocks" | "dim";

export function waitsOnText(refs: Ref[] | undefined): { lead: string; more: number } {
  if (!refs?.length) return { lead: "", more: 0 };
  return { lead: `Waits on ${refs[0].title || refs[0].id}`, more: refs.length - 1 };
}

export function compareSelectable(a: { repo: string; bead: Bead }, b: { repo: string; bead: Bead }): number {
  if (a.repo === b.repo && a.bead.rank && b.bead.rank) return a.bead.rank - b.bead.rank;
  const ab = (a.bead.waitsOn?.length ?? 0) > 0 ? 1 : 0;
  const bb = (b.bead.waitsOn?.length ?? 0) > 0 ? 1 : 0;
  if (ab !== bb) return ab - bb;
  if (a.bead.priority !== b.bead.priority) return a.bead.priority - b.bead.priority;
  const au = a.bead.unlocks?.length ?? 0;
  const bu = b.bead.unlocks?.length ?? 0;
  if (au !== bu) return bu - au;
  const ac = a.bead.created ?? "";
  const bc = b.bead.created ?? "";
  if (ac !== bc) return ac.localeCompare(bc);
  return a.bead.id.localeCompare(b.bead.id);
}

// One Backlog card gets "Next" when any bead is selectable, and none otherwise.
export function nextKey(repos: RepoBeads[], columnOf: (repo: string, b: Bead) => string): string {
  const candidates = repos.flatMap((r) =>
    r.beads.filter((b) => columnOf(r.name, b) === "backlog" && b.selectable).map((b) => ({ repo: r.name, bead: b })),
  );
  if (!candidates.length) return "";
  candidates.sort(compareSelectable);
  return `${candidates[0].repo}/${candidates[0].bead.id}`;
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
