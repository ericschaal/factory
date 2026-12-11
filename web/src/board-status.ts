export function boardTitle(needsYouCount: number): string {
  return needsYouCount > 0 ? `(${needsYouCount}) Factory board` : "Factory board";
}

export function connectionLabel(live: boolean, connected: boolean): string {
  if (live) return "Live";
  return connected ? "Reconnecting…" : "Connecting…";
}

type Read = { revision: number };

// Whether board v was read before the one shown: responses can arrive out
// of order, and an older one would put the board back as it was.
export function outdated(v: Read, shown: Read): boolean {
  return v.revision < shown.revision;
}
