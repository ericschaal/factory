import type { Result } from "./api";

// The moves the lead makes on a bead, each with the word its card shows
// while it is out and once it is answered.
export type Act = "approve" | "deny" | "queue" | "later" | "drop" | "send" | "takeBack";
const words: Record<Act, { going: string; done: string }> = {
  approve: { going: "Approving", done: "Approved" },
  deny: { going: "Denying", done: "Denied" },
  queue: { going: "Queuing", done: "Queued" },
  later: { going: "Setting aside", done: "Set aside" },
  drop: { going: "Dropping", done: "Dropped" },
  send: { going: "Sending", done: "Sent" },
  takeBack: { going: "Taking back", done: "Taken back" },
};

// A bead's mark: a move out (no version yet), one answered that the board
// shows from version on, or why the last move did not go through.
export type Mark = { act: Act; version?: number } | { refused: string };
// Marks by markKey.
export type Marks = Record<string, Mark>;
// What happened to a move: started, answered by the server, or the request
// itself failed.
export type Step = { act: Act } | { answer: Result } | { failed: string };

export const markKey = (repo: string, id: string) => `${repo}/${id}`;

export function inFlight(mark: Mark | undefined): Act | null {
  return mark && "act" in mark && mark.version === undefined ? mark.act : null;
}

function without(marks: Marks, key: string): Marks {
  const { [key]: _, ...rest } = marks;
  return rest;
}

type ReadVersions = ReadonlyMap<string, number>;

function reflects(key: string, version: number, reads: ReadVersions): boolean {
  const read = reads.get(key.slice(0, key.lastIndexOf("/")));
  return read !== undefined && read >= version;
}

export function step(marks: Marks, key: string, s: Step, reads: ReadVersions): Marks {
  if ("act" in s) return { ...marks, [key]: { act: s.act } };
  const m = marks[key];
  if (!m || !("act" in m) || m.version !== undefined) return marks;
  if ("failed" in s) return { ...marks, [key]: { refused: s.failed } };
  const r = s.answer;
  if (r.error) return { ...marks, [key]: { refused: r.error } };
  if (r.version === undefined || reflects(key, r.version, reads)) return without(marks, key);
  return { ...marks, [key]: { act: m.act, version: r.version } };
}

// The marks after a bulk drop of refs answers: a bead it did not drop loses
// its mark, as on an error, and the banner says why. The server names each
// dropped bead by its id, or by repo/id when it serves many repos.
export function answeredMany(marks: Marks, refs: { repo: string; id: string }[], r: Result, many: boolean, reads: ReadVersions): Marks {
  const dropped = new Set(r.dropped ?? []);
  for (const ref of refs) {
    const key = markKey(ref.repo, ref.id);
    marks = !r.error && dropped.has(many ? key : ref.id) ? step(marks, key, { answer: r }, reads) : clear(marks, key);
  }
  return marks;
}

export function shown(marks: Marks, reads: ReadVersions): Marks {
  const keep = Object.entries(marks).filter(([key, m]) => !("act" in m) || m.version === undefined || !reflects(key, m.version, reads));
  return keep.length === Object.keys(marks).length ? marks : Object.fromEntries(keep);
}

// The marks without key's, whatever it is: a bulk move the banner answers.
export const clear = (marks: Marks, key: string): Marks => (key in marks ? without(marks, key) : marks);

// The marks without key's refusal, once the lead has turned from it.
export function dismiss(marks: Marks, key: string): Marks {
  const m = marks[key];
  return m && "refused" in m ? without(marks, key) : marks;
}

// What the card says: the move's word while it is out, its past once
// answered, or the refusal.
export function label(m: Mark): { text: string; state: "going" | "done" | "refused" } {
  if ("refused" in m) return { text: m.refused, state: "refused" };
  if (m.version === undefined) return { text: `${words[m.act].going}…`, state: "going" };
  return { text: words[m.act].done, state: "done" };
}
