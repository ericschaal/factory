<script lang="ts">
  import { onMount, type Snippet } from "svelte";
  import Icon from "./Icon.svelte";

  let { label, width, opened, search, children }: {
    label: string;
    width: number;
    opened?: string;
    search: string;
    children: Snippet;
  } = $props();

  let viewport: HTMLDivElement;
  let content: HTMLDivElement;
  let visible = $state(0);
  let extent = $state(0);
  let left = $state(0);

  function measure() {
    visible = viewport.clientWidth;
    extent = Math.max(0, viewport.scrollWidth - visible);
    left = viewport.scrollLeft;
  }

  function reveal() {
    const node = content.querySelector<HTMLElement>('[aria-expanded="true"]') ?? content.querySelector<HTMLElement>(".hit");
    if (!node) return;
    const bounds = viewport.getBoundingClientRect();
    const card = node.getBoundingClientRect();
    if (card.left < bounds.left || card.right > bounds.right) {
      viewport.scrollLeft += (card.left + card.right - bounds.left - bounds.right) / 2;
    }
  }

  onMount(() => {
    const observer = new ResizeObserver(() => {
      measure();
      reveal();
    });
    observer.observe(viewport);
    observer.observe(content);
    return () => observer.disconnect();
  });

  $effect(() => {
    if (opened || search.trim()) reveal();
  });

  function pan(direction: number) {
    viewport.scrollBy({ left: direction * Math.floor(visible * 0.8) });
  }
</script>

<div class="frame" role="region" aria-label={label}>
  {#if extent}
    <div class="controls">
      <button class="back" aria-label="Scroll graph left" disabled={left <= 1} onclick={() => pan(-1)}><Icon name="right" /></button>
      <span class="track" aria-hidden="true">
        <span style:width="{100 * visible / (extent + visible)}%" style:left="{100 * left / (extent + visible)}%"></span>
      </span>
      <button aria-label="Scroll graph right" disabled={left >= extent - 1} onclick={() => pan(1)}><Icon name="right" /></button>
    </div>
  {/if}
  <div class="scroll" bind:this={viewport} onscroll={measure}>
    <div class="diagram" bind:this={content} style:min-width="{width * 0.92}px" style:max-width="{width * 1.24}px">
      {@render children()}
    </div>
  </div>
</div>

<style>
  .frame { --pad: clamp(16px, 2cqi, 24px); border-top: 1px solid var(--subtle); background: var(--raise); }
  .frame:last-child { border-radius: 0 0 var(--radius-l) var(--radius-l); }
  .scroll { padding: var(--pad); overflow-x: auto; scroll-padding-inline: var(--pad); scrollbar-width: thin; }
  .diagram { margin-inline: auto; position: relative; }
  .controls { display: flex; gap: var(--space-6); align-items: center; padding: var(--space-5) var(--pad) 0; }
  .controls + .scroll { padding-top: var(--space-6); }
  .track { flex: 1; background: var(--line); height: 4px; border-radius: var(--radius-pill); position: relative; overflow: hidden; }
  .track span { position: absolute; height: 100%; background: var(--accent); border-radius: inherit; }
  button { display: grid; place-items: center; color: var(--accent); padding: 0; width: 34px; height: 32px; border: 1px solid var(--line); border-radius: var(--radius-m); background: var(--panel); cursor: pointer; }
  button:disabled { color: var(--muted); opacity: 0.6; cursor: default; }
  button:hover:enabled { color: var(--accent); background: var(--tint); border-color: var(--accent); }
  .back :global(svg) { transform: rotate(180deg); }
  @media (prefers-reduced-motion: no-preference) {
    .scroll { scroll-behavior: smooth; }
  }
</style>
