import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

const dir = new URL("./", import.meta.url);
const tokened = /^\s*(border-radius|font-size|box-shadow)\s*:[^;}]*\d+(\.\d+)?px/;

// rawPx lists the declarations in css, outside :root, that give a radius, font size or shadow in raw px.
function rawPx(css: string): string[] {
  const rules = css.replace(/\/\*[\s\S]*?\*\//g, "").replace(/:root\s*\{[^}]*\}/g, "");
  return rules.split(/[;{}]/).filter((d) => tokened.test(d)).map((d) => d.trim());
}

function styles(file: string): string {
  const text = readFileSync(new URL(file, dir), "utf8");
  if (file.endsWith(".css")) return text;
  return [...text.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/g)].map((m) => m[1]).join("\n");
}

test("rawPx finds raw px radii, font sizes and shadows outside :root", () => {
  assert.deepEqual(rawPx(":root { --radius-m: 6px; } a { border-radius: 6px; font-size: var(--text-s); } b { box-shadow: 0 1px 2px red }"), [
    "border-radius: 6px",
    "box-shadow: 0 1px 2px red",
  ]);
  assert.deepEqual(rawPx("a { font-size: 12.5px; padding: 4px }"), ["font-size: 12.5px"]);
});

const files = readdirSync(dir).filter((f) => f === "app.css" || f.endsWith(".svelte"));

for (const file of files) {
  test(`${file} takes radii, font sizes and shadows from the tokens`, () => {
    assert.deepEqual(rawPx(styles(file)), []);
  });
}
