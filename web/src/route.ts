const stages = ["shaping", "queued", "building", "done", "later"] as const;
export type Stage = (typeof stages)[number];
export type BoardView = "merge" | "dependencies" | "usage";

export type Route = {
  key: string;
  bead?: { repo: string; id: string };
  stage?: Stage;
  view?: BoardView;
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
  const view = params.get("view");
  if (view === "merge" || view === "dependencies" || view === "usage") route.view = view;
  else if (stage) route.stage = stage;
  const repo = params.get("repo");
  if (repo && repo !== "all") route.repo = repo;
  return route;
}

export function format({ key, bead, stage, view, repo }: Route): string {
  const params = [new URLSearchParams({ key }).toString()];
  if (bead) params.push(`bead=${encodeURIComponent(bead.repo + "/" + bead.id).replaceAll("%2F", "/")}`);
  if (view) params.push(`view=${view}`);
  else if (stage) params.push(`stage=${stage}`);
  if (repo && repo !== "all") params.push(new URLSearchParams({ repo }).toString());
  return "#" + params.join("&");
}
