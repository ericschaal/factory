import type { Bead, Question } from "./api";

// What a Needs you card offers from the board's entry alone: answer its one
// question, approve its risks, queue it to adopt its branch, or open the
// panel for anything longer. Nothing outside Needs you, nor while it is
// being dropped. The order is the panel's, so the card and the panel offer
// the same act.
export type CardAct =
  | { kind: "none" }
  | { kind: "answer"; question: Question }
  | { kind: "approve"; risks: string[] }
  | { kind: "queue"; later: boolean }
  | { kind: "open"; label: string };

export function cardAct(b: Bead): CardAct {
  if (b.column !== "needs-you" || b.dropping) return { kind: "none" };
  if (b.waiting) return b.question ? { kind: "answer", question: b.question } : { kind: "open", label: "Answer" };
  if (b.replanning) return { kind: "none" };
  if (b.replanFailed) return { kind: "open", label: "See why" };
  if (b.questions) return { kind: "open", label: b.questions === 1 ? "Answer it" : `Answer ${b.questions}` };
  if (!b.seen) return { kind: "open", label: "Open" };
  if (b.meetsBar && b.toApprove?.length) return { kind: "approve", risks: b.toApprove };
  if (b.canQueue) return { kind: "queue", later: !!b.canLater };
  return { kind: "open", label: "Open" };
}

// The panel's opening lines from a description: its You get and Watch out
// lines, or its first paragraph when it has neither.
export function intro(description: string): { get?: string; watch?: string; lead?: string } {
  const text = description.trim();
  const line = (label: string) => text.match(new RegExp(`^${label}:\\s*(.+)$`, "m"))?.[1].trim();
  const get = line("You get");
  const watch = line("Watch out");
  if (get || watch) return { get, watch };
  const lead = text.split(/\n\s*\n/)[0].trim();
  return lead ? { lead } : {};
}

export function prLabel(url: string): string | undefined {
  const number = /^https?:\/\/[^/?#]+\/[^/?#]+\/[^/?#]+\/pull\/(\d+)\/?(?:[?#].*)?$/.exec(url)?.[1];
  return number ? `#${number}` : undefined;
}
