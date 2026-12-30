export type Tokens = {
  input?: number;
  output?: number;
  cache_read?: number;
  cache_write?: number;
  cost_usd?: number;
};

export type Usage = Tokens & {
  runs: number;
  seconds: number;
  usd: number;
  estimated: number;
  unknown: number;
  missing: number;
  inferred: number;
  changes: number;
  reworkUSD: number;
};

export type UsageRun = {
  id: string;
  time: string;
  stage: string;
  outcome: string;
  total: Usage;
  models: (Tokens & { model: string; inferred?: boolean; estimated_usd?: number; unpriced?: boolean })[];
};

type Group = Usage & { label: string };
type Summary = {
  checks?: string[];
  total: Usage;
  stages: Group[];
  models: Group[];
  days: Group[];
  outcomes: { merged: number; escalated: number; escapes: number; reviewed: number; accepted: number };
};

export type UsageReport = { week: Summary; all: Summary };

export const tokens = (u: Tokens) => (u.input ?? 0) + (u.output ?? 0) + (u.cache_read ?? 0) + (u.cache_write ?? 0);
export const dollars = (v: number) => v > 0 && v < .01 ? "<$0.01" : "$" + v.toFixed(2);
export function cost(u: Usage): string {
  if (u.unknown && !u.usd) return "Unpriced";
  return (u.estimated ? "≈" : "") + dollars(u.usd) + (u.unknown ? "+" : "");
}

export function duration(seconds: number): string {
  if (!seconds) return "—";
  if (seconds < 60) return seconds + "s";
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return minutes + "m " + seconds % 60 + "s";
  return Math.floor(minutes / 60) + "h " + minutes % 60 + "m";
}
