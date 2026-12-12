import type { Bead, Ref } from "./api";
import { matches } from "./search.ts";
import { columnLabels } from "./graph.ts";
import { mergeSignal, type MergeInfo } from "./mergeline.ts";

export type Dependency = Ref & {
  bead?: Bead;
  waits: Set<string>;
  unlocks: Set<string>;
};

export type Group = {
  nodes: Dependency[];
  waiting: number;
};

export function workStatus(b?: Bead, merge?: MergeInfo) {
  if (!b) return { text: "Off board", tone: "quiet" };
  if (b.atMerge) {
    const tone = merge?.stale || merge?.held.length ? "waiting" : merge?.row?.tone;
    return { text: mergeSignal(merge), tone: tone === "ok" ? "active" : tone === "alarm" ? "attention" : "waiting" };
  }
  const stage = columnLabels[b.column as keyof typeof columnLabels] ?? b.column;
  const text = b.signal || (b.place ? `${stage} #${b.place}` : stage);
  if (b.needs || b.column === "needs-you") return { text, tone: "attention" };
  if (b.column === "building") return { text, tone: "active" };
  return { text, tone: b.waitsOn?.length ? "waiting" : "quiet" };
}

// Reconstruct both ends even if one of them is only a reference on the board.
export function dependencies(beads: Bead[]) {
  const board = new Map(beads.map((b) => [b.id, b]));
  const nodes = new Map<string, Dependency>();
  function node(ref: Ref) {
    let n = nodes.get(ref.id);
    if (!n) {
      const bead = board.get(ref.id);
      n = { id: ref.id, title: bead?.title || ref.title || ref.id, bead, waits: new Set(), unlocks: new Set() };
      nodes.set(n.id, n);
    }
    return n;
  }
  function link(from: Ref, to: Ref) {
    node(from).unlocks.add(to.id);
    node(to).waits.add(from.id);
  }
  for (const b of beads) {
    for (const ref of b.waitsOn ?? []) link(ref, b);
    for (const ref of b.unlocks ?? []) link(b, ref);
  }

  // Keep independent groups separate, so a filter can retain the complete
  // context for a match without bringing in unrelated work.
  const groups: Group[] = [];
  const seen = new Set<string>();
  for (const start of nodes.values()) {
    if (seen.has(start.id)) continue;
    const group = [start];
    seen.add(start.id);
    let waiting = 0;
    for (const n of group) {
      if (n.waits.size) waiting++;
      for (const id of [...n.waits, ...n.unlocks]) {
        if (seen.has(id)) continue;
        seen.add(id);
        group.push(nodes.get(id)!);
      }
    }
    groups.push({ nodes: group, waiting });
  }
  return { nodes, groups };
}

export function matchingGroups(groups: Group[], search: string) {
  if (!search.trim()) return groups;
  return groups.filter((g) => g.nodes.some((n) => matches(n.bead ?? n, search)));
}

export const nodeWidth = 224;
export const nodeHeight = 116;
const columnGap = 76;
const rowGap = 20;

type Point = { x: number; y: number; node: Dependency };
type Edge = { from: string; to: string; path: string; arrow: string };

// Keep a single stem for a large fan instead of stacking arrowheads and
// drawing nearly parallel curves all the way to the same card.
function branch(start: number, sy: number, mid: number, end: number, ey: number) {
  const radius = Math.min(12, Math.abs(ey - sy) / 2);
  const dy = Math.sign(ey - sy) * radius;
  return `M${start} ${sy} H${mid - radius} Q${mid} ${sy} ${mid} ${sy + dy} V${ey - dy} Q${mid} ${ey} ${mid + radius} ${ey} H${end}`;
}

// A node enters the next column only after every prerequisite has been
// placed. A cycle has no valid order, so its group uses the explicit list.
export function diagram(group: Group) {
  const byID = new Map(group.nodes.map((n) => [n.id, n]));
  const remaining = new Map(group.nodes.map((n) => [n.id, n.waits.size]));
  const layers: Dependency[][] = [];
  let layer = group.nodes.filter((n) => !n.waits.size);
  let count = 0;
  while (layer.length) {
    layers.push(layer);
    count += layer.length;
    const next: Dependency[] = [];
    for (const node of layer) {
      for (const id of node.unlocks) {
        const left = remaining.get(id)! - 1;
        remaining.set(id, left);
        if (!left) next.push(byID.get(id)!);
      }
    }
    layer = next;
  }
  if (count < group.nodes.length) return null;

  const rows = layers.reduce((max, layer) => Math.max(max, layer.length), 0);
  const height = rows * (nodeHeight + rowGap) - rowGap;
  const width = layers.length * (nodeWidth + columnGap) - columnGap;
  const points = new Map<string, Point>();
  const edges: Edge[] = [];
  const stride = nodeWidth + columnGap;
  let bypasses = 0;
  layers.forEach((column, i) => {
    const top = Math.min(1, (rows - column.length) / 2) * (nodeHeight + rowGap);
    column.forEach((node, j) => {
      const x = i * stride;
      const y = top + j * (nodeHeight + rowGap);
      points.set(node.id, { x, y, node });
      for (const from of node.waits) {
        if (points.get(from)!.x + stride < x) bypasses++;
      }
    });
  });
  // Long edges travel above the intervening cards, in their own lanes.
  const extra = bypasses ? 12 + bypasses * 10 : 0;
  for (const p of points.values()) p.y += extra;
  let lane = 0;
  for (const { node, x, y } of points.values()) {
    let inlet = 0;
    const incoming = [...node.waits].map((id) => points.get(id)!).sort((a, b) => a.x - b.x || a.y - b.y);
    const join = incoming.length > 3 && layers[x / stride].length === 1 && incoming[0].x + stride === x;
    for (const source of incoming) {
      const from = source.node.id;
      const start = source.x + nodeWidth;
      const sy = source.y + nodeHeight / 2;
      const end = x - 9;
      const offset = join ? 0 : (inlet++ - (node.waits.size - 1) / 2) * Math.min(20, 84 / node.waits.size);
      const ey = y + nodeHeight / 2 + offset;
      const mid = start + columnGap / 2;
      let path = `M${start} ${sy} C${mid} ${sy} ${mid} ${ey} ${end} ${ey}`;
      if (source.x + stride < x) {
        const top = 2 + lane++ * 10;
        path = `M${start} ${sy} q22 0 22 -22 V${top + 12} q0 -12 12 -12 H${x - 42} q12 0 12 12 V${ey - 18} q0 18 21 18`;
      } else if (join || (source.node.unlocks.size > 3 && layers[source.x / stride].length === 1)) {
        path = branch(start, sy, mid, end, ey);
      }
      edges.push({ from, to: node.id, path, arrow: `M${end - 1} ${ey - 4.5} l8 4.5 -8 4.5z` });
    }
  }
  return { points: [...points.values()], edges, width, height: height + extra };
}
