// What the page does when the event stream announces a board version.
export type Announced = "skip" | "read" | "after";

// announcedVersion is the version a "changed" event's lastEventId names, or
// undefined when the id is missing or not a version.
export function announcedVersion(id: string): number | undefined {
  return /^\d+$/.test(id) ? Number(id) : undefined;
}

// onAnnounce decides whether an announced version needs a read: none when
// the shown board already has it, one after the read in flight returns when
// there is one, and one now otherwise. An unknown version is always read.
export function onAnnounce(announced: number | undefined, shown: number | undefined, reading: boolean): Announced {
  if (announced === undefined) return "read";
  if (shown !== undefined && shown >= announced) return "skip";
  return reading ? "after" : "read";
}

// readTimeout is how long one board read, its body included, may take
// before it is aborted, so a stalled read cannot hold back the reads
// announced while it was in flight.
export const readTimeout = 30_000;
