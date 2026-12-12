export type Own = "none" | "text";

// The option a question shows picked: the lead's pick, else the recommended
// one, else their own words when the question takes them.
export function selected(value: string | undefined, pick: string, own: Own): string {
  return value || pick || (own === "text" ? "own" : "");
}
