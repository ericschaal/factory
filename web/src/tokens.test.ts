import { test } from "node:test";
import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";

const dir = new URL("./", import.meta.url);
const tokened = /^\s*(border-radius|font-size|box-shadow)\s*:[^;}]*(\d|\.\d)px/i;

// rawPx lists the declarations in css that give a radius, font size or shadow in raw px.
function rawPx(css: string): string[] {
  const rules = css.replace(/\/\*[\s\S]*?\*\//g, "");
  return rules.split(/[;{}]/).filter((d) => tokened.test(d)).map((d) => d.trim());
}

// withoutRoot drops the :root blocks, where app.css defines the tokens.
function withoutRoot(css: string): string {
  return css.replace(/:root\s*\{[^}]*\}/gi, "");
}

// styles is what the raw px rule applies to in a file: app.css outside :root, or a component's <style> blocks.
function styles(file: string): string {
  const text = readFileSync(new URL(file, dir), "utf8");
  if (file.endsWith(".css")) return withoutRoot(text);
  return [...text.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)].map((m) => m[1]).join("\n");
}

test("rawPx finds raw px radii, font sizes and shadows", () => {
  assert.deepEqual(rawPx("a { border-radius: 6px; font-size: var(--text-s); } b { box-shadow: 0 1px 2px red }"), [
    "border-radius: 6px",
    "box-shadow: 0 1px 2px red",
  ]);
  assert.deepEqual(rawPx("a { font-size: 12.5px; padding: 4px }"), ["font-size: 12.5px"]);
});

test("rawPx matches property names and the px unit in any case", () => {
  assert.deepEqual(rawPx("a { font-size: 15PX } b { Border-Radius: 4Px; } c { BOX-SHADOW: 0 0 .5px red }"), [
    "font-size: 15PX",
    "Border-Radius: 4Px",
    "BOX-SHADOW: 0 0 .5px red",
  ]);
});

test("rawPx exempts no :root block of its own", () => {
  assert.deepEqual(rawPx(":root { font-size: 14px; }"), ["font-size: 14px"]);
});

test("withoutRoot keeps the declarations outside :root", () => {
  assert.deepEqual(rawPx(withoutRoot(":root { --radius-m: 6px; font-size: 14px; } a { border-radius: 6px }")), ["border-radius: 6px"]);
});

const files = readdirSync(dir).filter((f) => f === "app.css" || f.endsWith(".svelte"));

for (const file of files) {
  test(`${file} takes radii, font sizes and shadows from the tokens`, () => {
    assert.deepEqual(rawPx(styles(file)), []);
  });
}
