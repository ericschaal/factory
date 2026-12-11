import type { Bead, Detail, Question } from "./api";

// What a Needs you card offers from the board's entry alone: answer its one
// question, approve its risks, queue it to adopt its branch, or open the
// panel for anything longer. Nothing outside Needs you, nor while it is
// being dropped. The order is the panel's, so the card and the panel offer
// the same act.
export type CardAct =
  | { kind: "none" }
  | { kind: "answer"; question: Question }
  | { kind: "replan"; question: NonNullable<Bead["planQuestion"]> }
  | { kind: "approve"; risks: string[] }
  | { kind: "queue"; later: boolean }
  | { kind: "open"; label: string };

export function cardAct(b: Bead): CardAct {
  if (b.column !== "needs-you" || b.dropping) return { kind: "none" };
  if (b.waiting) return b.question ? { kind: "answer", question: b.question } : { kind: "open", label: "Answer" };
  if (b.replanning) return { kind: "none" };
  if (b.replanFailed) return { kind: "open", label: "See why" };
  if (b.planQuestion) return { kind: "replan", question: b.planQuestion };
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

// What kind of work a bead type is, in the lead's words; an epic, or a type
// bd adds later, is none.
export function kind(type: string): "Fix" | "Feature" | "Improve" | undefined {
  switch (type) {
    case "bug":
      return "Fix";
    case "feature":
      return "Feature";
    case "task":
    case "chore":
      return "Improve";
  }
  return undefined;
}

// A card's meta line: its priority, kind and goal, and whether it says
// Urgent.
export function cardMeta(b: Bead): { text: string; urgent: boolean } {
  const text = [`P${b.priority}`, kind(b.type), b.goal].filter(Boolean).join(" · ");
  return { text, urgent: !!b.urgent };
}

// What the panel's header says of its bead after its repo and id: its kind,
// urgent when it is, its priority and its size.
export function headerFacts(b: Bead | Detail): string {
  return [kind(b.type), b.urgent && "urgent", `P${b.priority}`, b.size && `size ${b.size}`].filter(Boolean).join(" · ");
}

export function prLabel(url: string): string | undefined {
  const number = /^https?:\/\/[^/?#]+\/[^/?#]+\/[^/?#]+\/pull\/(\d+)\/?(?:[?#].*)?$/.exec(url)?.[1];
  return number ? `#${number}` : undefined;
}

export function beadSource(b: Pick<Bead, "source" | "sourceMeans" | "from" | "fromPR">) {
  if (!b.source) return undefined;
  const parts: { text: string; href?: string; bead?: string; title?: string }[] = [
    { text: b.sourceMeans || b.source },
  ];
  const href = b.fromPR;
  const linkedPR = href && prLabel(href);
  const pr = linkedPR || (href && /^#\d+$/.test(href) ? href : undefined);
  if (pr || b.from) parts.push({ text: " From " });
  if (pr) parts.push(linkedPR ? { text: pr, href } : { text: pr });
  if (b.from) {
    if (pr) parts.push({ text: " (" });
    parts.push({ text: b.from.id, bead: b.from.id, title: b.from.title });
    if (pr) parts.push({ text: ")" });
  }
  if (pr || b.from) parts.push({ text: "." });
  return { tag: b.source, line: parts.map((p) => p.text).join(""), parts };
}
