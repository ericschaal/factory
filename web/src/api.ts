// The board's API (internal/board). The key comes from the link factory
// board printed, in the fragment, and is kept in memory only.

export type Bead = {
  id: string;
  title: string;
  type: string;
  priority: number;
  size?: string;
  column: string;
  risks?: string[];
  waiting?: boolean;
  dropping?: boolean;
  holder?: string;
  ready?: boolean;
  selectable?: boolean;
  seen?: string;
  notWhy?: string;
};

export type RepoBeads = { name: string; beads: Bead[]; error?: string };
export type View = { columns: string[]; repos: RepoBeads[] };
export type Result = { message?: string; error?: string; stale?: boolean };

export const key = new URLSearchParams(location.hash.slice(1)).get("key") ?? "";

export async function board(): Promise<View> {
  const r = await fetch("/api/board", { headers: { "X-Factory-Key": key } });
  if (!r.ok) throw new Error(`${r.status} ${(await r.text()).trim()}`);
  return r.json();
}

async function move(path: string, body: object): Promise<Result> {
  const r = await fetch(path, {
    method: "POST",
    headers: { "X-Factory-Key": key, "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
  try {
    return await r.json();
  } catch {
    return { error: `${r.status} ${r.statusText}` };
  }
}

export const select = (repo: string, b: Bead) => move("/api/select", { repo, id: b.id, seen: b.seen });
export const drop = (repo: string, b: Bead) => move("/api/drop", { repo, id: b.id });
