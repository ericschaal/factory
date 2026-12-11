// What a question's options offer besides their own letters: nothing, a
// "Something else" row that takes the lead's words, or one that hands the
// question on (the card opens the panel).
export type Own = "none" | "text" | (() => void);

// The option a question shows picked: the lead's pick, else the recommended
// one, else their own words when the question takes them.
export function selected(value: string | undefined, pick: string, own: Own): string {
  return value || pick || (own === "text" ? "own" : "");
}
