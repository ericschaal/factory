export function boardTitle(needsYouCount: number): string {
  return needsYouCount > 0 ? `(${needsYouCount}) Factory board` : "Factory board";
}

export function connectionLabel(live: boolean, connected: boolean): string {
  if (live) return "Live";
  return connected ? "Reconnecting…" : "Connecting…";
}
