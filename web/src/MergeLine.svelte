<script lang="ts">
  import { onDestroy } from "svelte";
  import type { LineSnapshot } from "./api";
  import { heldText, lineHeader, lineRows, staleText, type Row } from "./mergeline";

  let { line, repo = "" }: { line: LineSnapshot; repo?: string } = $props();

  // The clock the staleness is read against.
  let now = $state(Date.now());
  const timer = setInterval(() => (now = Date.now()), 30_000);
  onDestroy(() => clearInterval(timer));

  const rows = $derived(lineRows(line));
  const stale = $derived(staleText(line, now));
  const held = $derived(heldText(line));
</script>

{#snippet item(r: Row, place: number)}
  <li class="row">
    <span class="top">
      {#if place}<span class="place">#{place}</span>{/if}
      <a href={r.url} target="_blank" rel="noreferrer" title={r.title}>{r.pr}</a>
      <span class="title">{r.title}</span>
    </span>
    <span class="chips">
      {#each r.chips as c, i (i)}<span class="chip tone-{c.tone}">{c.text}</span>{/each}
    </span>
    <span class="next">{r.next}</span>
  </li>
{/snippet}

<section class="mergeline" class:stale aria-label="Merge line{repo ? ` of ${repo}` : ''}">
  <header>
    <h3>Merge line{#if repo} <span class="repo">{repo}</span>{/if}</h3>
    <span class="meta">{lineHeader(line)}{#if stale} · <span class="seen">{stale}</span>{/if}</span>
  </header>
  {#if held}<p class="held">{held}</p>{/if}
  {#if rows.line.length}
    <ol>{#each rows.line as r, i (r.id)}{@render item(r, i + 1)}{/each}</ol>
  {/if}
  {#if rows.outside.length}
    <p class="sub">Waiting outside the line</p>
    <ul>{#each rows.outside as r (r.id)}{@render item(r, 0)}{/each}</ul>
  {/if}
</section>

<style>
  .mergeline { border: 1px solid var(--line); border-radius: var(--radius-l); background: var(--panel); padding: var(--space-4) var(--space-5); display: flex; flex-direction: column; gap: var(--space-3); }
  .mergeline.stale { opacity: 0.55; filter: grayscale(1); }
  .seen { color: var(--ink); font-weight: 600; }
  header { display: flex; align-items: baseline; justify-content: space-between; gap: var(--space-4); }
  h3 { margin: 0; font-size: var(--text-s); font-weight: 600; }
  .repo, .meta, .sub, .place { color: var(--muted); font-size: var(--text-xs); font-weight: 400; }
  .sub { margin: 0; }
  .held { margin: 0; color: var(--ask); font-size: var(--text-xs); }
  ol, ul { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: var(--space-3); }
  .row { display: flex; flex-direction: column; gap: var(--space-2); }
  .top { display: flex; align-items: baseline; gap: var(--space-3); min-width: 0; }
  .top a { color: var(--accent); font-variant-numeric: tabular-nums; flex: none; }
  .title { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; font-size: var(--text-s); }
  .chips { display: flex; flex-wrap: wrap; gap: var(--space-2); }
  .chip { font-size: var(--text-xs); border: 1px solid currentColor; border-radius: var(--radius-pill); padding: 0 var(--space-3); }
  .tone-ok { color: var(--accent); }
  .tone-ask { color: var(--ask); }
  .tone-alarm { color: var(--alarm); }
  .next { font-size: var(--text-xs); color: var(--soft); }
</style>
