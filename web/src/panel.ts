import type { Bead, Detail } from "./api";

// Whether the panel reads its bead again after a board reload: when it has
// shown nothing yet, or the board has the bead at another update time or
// content hash than the panel last read.
export function rereads(shown: Detail | null, onBoard: Bead | undefined): boolean {
  if (!shown) return true;
  if (!onBoard) return false;
  return onBoard.updated !== shown.updated || (!!onBoard.seen && onBoard.seen !== shown.hash);
}
