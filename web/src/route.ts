const stages = ["shaping", "queued", "building", "done", "later"] as const;
export type Stage = (typeof stages)[number];

export type Route = {
  key: string;
  bead?: { repo: string; id: string };
  stage?: Stage;
  repo?: string;
};

export function parse(hash: string): Route {
  const params = new URLSearchParams(hash.replace(/^#/, ""));
  const route: Route = { key: params.get("key") ?? "" };
  const bead = params.get("bead") ?? "";
  const slash = bead.lastIndexOf("/");
  if (slash > 0 && slash < bead.length - 1) {
    route.bead = { repo: bead.slice(0, slash), id: bead.slice(slash + 1) };
  }
  const stage = stages.find((stage) => stage === params.get("stage"));
  if (stage) route.stage = stage;
  const repo = params.get("repo");
  if (repo && repo !== "all") route.repo = repo;
  return route;
}

export function format({ key, bead, stage, repo }: Route): string {
  const params = [new URLSearchParams({ key }).toString()];
  if (bead) params.push(`bead=${encodeURIComponent(bead.repo + "/" + bead.id).replaceAll("%2F", "/")}`);
  if (stage) params.push(`stage=${stage}`);
  if (repo && repo !== "all") params.push(new URLSearchParams({ repo }).toString());
  return "#" + params.join("&");
}
