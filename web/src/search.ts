// Whether a card shows under the board's search text: its title or id
// contains the text, ignoring case. No text shows every card.
export function matches(card: { id: string; title: string }, text: string): boolean {
  const q = text.trim().toLowerCase();
  if (!q) return true;
  return card.title.toLowerCase().includes(q) || card.id.toLowerCase().includes(q);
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
