import type { View } from "./api";

// What the page does when the event stream announces a board version.
export type Announced = "skip" | "read" | "after";

// announcedVersion is the version a "changed" event's lastEventId names, or
// undefined when the id is missing or not a version.
export function announcedVersion(id: string): number | undefined {
  return /^\d+$/.test(id) ? Number(id) : undefined;
}

type Shown = { version: number; settled: boolean };

// onAnnounce decides whether an announced version needs a read: none when
// the shown board is newer, or of that version and settled, one after the
// read in flight returns when there is one, and one now otherwise. Later
// publications can change a repo's data under the same version, so an
// unsettled board of it is read again. An unknown version is always read.
export function onAnnounce(announced: number | undefined, shown: Shown | undefined, reading: boolean): Announced {
  if (announced === undefined) return "read";
  if (shown && (shown.version > announced || (shown.version === announced && shown.settled))) return "skip";
  return reading ? "after" : "read";
}

// A goal answer the server took: the board shows it from version on.
export type GoalAnswer = { repo: string; id: string; version: number };

// goalAnswerShown says whether board v has read answer a, so its question
// can be asked again if v still shows it. A repo with an error or an older
// read keeps its idle goals as they were, and so does an unsettled board
// until the repo's goals are read: there, only the goal having left the idle
// ones shows the answer.
export function goalAnswerShown(a: GoalAnswer, v: Pick<View, "version" | "settled" | "repos"> | null): boolean {
  if (!v || v.version < a.version) return false;
  const repo = v.repos.find((r) => r.name === a.repo);
  if (!repo) return true;
  if (repo.error || repo.read < a.version) return false;
  return v.settled || !repo.idle.includes(a.id);
}

// readTimeout is how long one board read, its body included, may take
// before it is aborted, so a stalled read cannot hold back the reads
// announced while it was in flight. It outlasts readDeadline in
// internal/board, which bounds the first snapshot a cold server waits for.
export const readTimeout = 90_000;
