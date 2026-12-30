import type { Bead, Detail } from "./api";

// The journal can finish a run without changing the bead itself.
export function revision(onBoard: Bead | undefined): string {
  return onBoard ? `${onBoard.updated} ${onBoard.seen ?? ""} ${onBoard.usage?.runs ?? 0}` : "";
}

// Whether the board has the bead at the update time and content hash the
// panel's read shows.
export function sameRevision(shown: Detail, onBoard: Bead): boolean {
  return onBoard.updated === shown.updated && (!onBoard.seen || onBoard.seen === shown.hash);
}

// Whether the bead's drop failed, as the read or the board saw it: the
// dispatcher records a failure without changing the bead, so either may have
// seen it first. A read without a hash leaves the board's hash unchecked.
export function dropFailed(shown: Detail, onBoard: Bead | undefined): boolean {
  if (shown.dropFailed) return true;
  if (!onBoard?.dropFailed || onBoard.updated !== shown.updated) return false;
  return !onBoard.seen || !shown.hash || onBoard.seen === shown.hash;
}

// Whether the panel reads its bead again after a board reload: when it has
// shown nothing yet, or the board has the bead at another update time or
// content hash than the panel last read; but not while a read started at the
// board's current revision is still out or has failed, which waits for Retry
// (held is that read's revision).
export function rereads(shown: Detail | null, onBoard: Bead | undefined, held: string | null = null): boolean {
  if (held !== null && held === revision(onBoard)) return false;
  if (!shown) return true;
  if (!onBoard) return false;
  return !sameRevision(shown, onBoard) || (onBoard.usage?.runs ?? 0) > (shown.usage?.runs ?? 0);
}

export type Shown =
  | { bead: Detail; acts: true }
  | { bead: Bead | null; acts: false };

// What the panel shows of its bead: the full read once it has answered, the
// board's entry until then, or nothing. Acts render from the full read only,
// since a move names the bead as it is now.
export function shown(d: Detail | null, onBoard: Bead | undefined): Shown {
  if (d) return { bead: d, acts: true };
  return { bead: onBoard ?? null, acts: false };
}

export type Links = Pick<Bead, "id" | "title" | "waitsOn" | "unlocks">;

// The dependency links the panel shows: the read's, unless the board has
// published a newer read of the repo than the one the read's links came
// from (a blocker can close without the bead itself changing), or the bead
// is off the board.
export function links(d: Detail, onBoard: Bead | undefined, boardNewer: boolean): Links {
  const src = onBoard && boardNewer ? onBoard : d;
  return { id: d.id, title: d.title, waitsOn: src.waitsOn, unlocks: src.unlocks };
}

type Provenance = Pick<Bead, "source" | "sourceMeans" | "from" | "fromPR">;

export function provenance(d: Detail, onBoard: Bead | undefined, boardNewer: boolean): Provenance {
  if (!onBoard || !boardNewer) return d;
  if (!sameRevision(d, onBoard) || !onBoard.from || onBoard.from.id !== d.from?.id) return onBoard;
  return {
    source: onBoard.source,
    sourceMeans: onBoard.sourceMeans,
    from: { id: onBoard.from.id, title: onBoard.from.title || d.from.title },
    fromPR: provenancePR(d, onBoard),
  };
}

function provenancePR(detail: Detail, board: Bead): string | undefined {
  const description = board.fromDescriptionUnread ? detail : board;
  if (description.fromPRSource === "description" && description.fromPR && !description.fromPRNumber) {
    return description.fromPR;
  }
  const origin = board.fromOriginRead ? board : detail;
  const url = origin.fromPRSource === "origin" ? origin.fromPR : undefined;
  const number = description.fromPRNumber;
  if (number) {
    return url?.endsWith("/pull/" + number.slice(1)) ? url : number;
  }
  return url;
}

// How long a read of the bead may take before the panel gives up on it and
// offers Retry.
export const readDeadline = 20_000;

// The heading and lede of the panel's Queue it section: a bead that adopts a
// branch, one refinement shapes first, one the lead set aside, a shaped one
// that joins the queue on its turn, or one that meets the bar but waits for
// the lead.
export function queueCopy(d: Bead | Detail): { heading: string; lede: string } {
  if (d.needs) return { heading: "It adopts a branch", lede: "Queueing it finds or opens the branch's PR." };
  if (d.shapeFirst)
    return {
      heading: "Not shaped yet",
      lede: "Queue it sends it to be shaped first; it then joins the queue by itself. A risk it names still waits for your Approve.",
    };
  if (d.setAside) return { heading: "Set aside until you queue it", lede: "You said not now, so it waits for you. Queue it puts it in now." };
  if (d.shaped) return { heading: "Shaped, waiting for room", lede: "It joins the queue on its turn. Queue it puts it in now." };
  return { heading: "Waiting for you", lede: "It meets the bar but does not join the queue by itself. Queue it puts it in now." };
}

// Whether the panel shows the planner's form for its bead: one in Needs you
// or Shaping that is not ready and may go to the planner.
export function plannerForm(d: Detail): boolean {
  return (d.column === "needs-you" || d.column === "shaping") && !d.ready && !d.notReplannable;
}

// Whether the panel offers Queue it beside the planner's form: refinement
// would shape it first.
export function queueBesidePlanner(d: Detail): boolean {
  return plannerForm(d) && !!d.canQueue && !!d.shapeFirst;
}

export type Escape = "close" | "blur" | "stay";

// What Escape does with the panel open: in a text box it only leaves the
// box, so the words typed stay; elsewhere it closes the panel, unless a move
// is out. A key held down repeats, and does nothing: closing after leaving a
// box takes a press of its own.
export function escapeKey(inTextField: boolean, busy: boolean, repeat: boolean): Escape {
  if (repeat) return "stay";
  if (inTextField) return "blur";
  return busy ? "stay" : "close";
}
