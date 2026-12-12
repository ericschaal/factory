import { deepStrictEqual, strictEqual } from "node:assert";
import { test } from "node:test";
import { format, parse, type Route, type Stage } from "./route.ts";

test("round-trips the board view with the key first", () => {
  const route: Route = {
    key: "secret +&#%",
    bead: { repo: "team/my repo", id: "bead+#42" },
    stage: "building",
    repo: "other & repo",
  };
  const hash = format(route);
  strictEqual(hash, "#key=secret+%2B%26%23%25&bead=team/my%20repo/bead%2B%2342&stage=building&repo=other+%26+repo");
  deepStrictEqual(parse(hash), route);
});

test("restores every pipeline stage", () => {
  const stages: Stage[] = ["shaping", "queued", "building", "done", "later"];
  for (const stage of stages) {
    const route = { key: "secret", stage };
    deepStrictEqual(parse(format(route)), route);
  }
});

test("keeps the merge view when opening a bead and ignores unknown views", () => {
  const route: Route = { key: "secret", view: "merge", repo: "r", bead: { repo: "r", id: "b" } };
  deepStrictEqual(parse(format(route)), route);
  deepStrictEqual(parse("#key=k&view=invalid&stage=done"), { key: "k", stage: "done" });
  deepStrictEqual(parse("#key=k&view=merge&stage=done"), { key: "k", view: "merge" });
});

test("defaults to the overview and all repos", () => {
  for (const hash of [
    "#key=secret",
    "#key=secret&stage=overview&repo=all",
    "#key=secret&stage=unknown&repo=",
    "#key=secret&bead=repo/",
    "#key=secret&bead=/id",
    "#key=secret&bead=id",
  ]) {
    deepStrictEqual(parse(hash), { key: "secret" }, hash);
  }
  strictEqual(format({ key: "secret", repo: "all" }), "#key=secret");
});

test("keeps a bead independently of the repo filter and accepts encoded slashes", () => {
  deepStrictEqual(parse("#key=secret&bead=unlisted%2Fid&repo=other"), {
    key: "secret",
    bead: { repo: "unlisted", id: "id" },
    repo: "other",
  });
});

test("preserves the missing-key state", () => {
  deepStrictEqual(parse(""), { key: "" });
  strictEqual(format({ key: "" }), "#key=");
});
