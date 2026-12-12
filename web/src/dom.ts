// Lets a node test mount Svelte components: it compiles .svelte files on
// import and puts a happy-dom window on globalThis. Import it before them.
import { existsSync, readFileSync } from "node:fs";
import { registerHooks } from "node:module";
import { Window } from "happy-dom";
import { compile } from "svelte/compiler";

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier.startsWith("./") && context.parentURL?.startsWith(new URL("./", import.meta.url).href)) {
      const file = new URL(specifier + ".ts", context.parentURL);
      if (existsSync(file)) return nextResolve(file.href, context);
    }
    return nextResolve(specifier, context);
  },
  load(url, context, nextLoad) {
    if (!url.endsWith(".svelte")) return nextLoad(url, context);
    const source = readFileSync(new URL(url), "utf8");
    return { format: "module", source: compile(source, { filename: url }).js.code, shortCircuit: true };
  },
});

export const window = new Window();
for (const name of ["window", "document", "navigator", "Node", "Element", "HTMLElement", "HTMLMediaElement", "HTMLTextAreaElement", "HTMLInputElement", "Text", "Comment", "Event", "CustomEvent", "customElements", "MutationObserver", "ResizeObserver", "location", "CSS", "getComputedStyle", "requestAnimationFrame", "cancelAnimationFrame"] as const) {
  Object.defineProperty(globalThis, name, { configurable: true, value: name === "window" ? window : window[name] });
}

