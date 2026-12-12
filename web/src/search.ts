import { prLabel } from "./card.ts";

export function matches(card: { id: string; title: string; pr?: string; source?: string }, text: string): boolean {
  const q = text.trim().toLowerCase();
  if (!q) return true;
  if (card.title.toLowerCase().includes(q) || card.id.toLowerCase().includes(q) || card.source?.toLowerCase().includes(q)) return true;
  const pr = card.pr?.startsWith("#") ? card.pr : prLabel(card.pr ?? "");
  return pr !== undefined && pr.includes(q);
}

// Whether a key press lands in a field the lead types into, where keys like
// `/` and Escape belong to the field.
export function inTextField(t: EventTarget | null): boolean {
  return (
    t instanceof HTMLTextAreaElement ||
    (t instanceof HTMLInputElement && !["radio", "checkbox", "button", "submit", "reset"].includes(t.type)) ||
    (t instanceof HTMLElement && t.isContentEditable)
  );
}
