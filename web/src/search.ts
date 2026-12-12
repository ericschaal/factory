import { prLabel } from "./card.ts";

type SearchItem = { id: string; title: string; pr?: string; source?: string };

export function matches(item: SearchItem, text: string, related?: SearchItem): boolean {
  const q = text.trim().toLowerCase();
  return !q || includes(item, q) || (!!related && includes(related, q));
}

function includes(card: SearchItem, q: string): boolean {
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
