<script lang="ts">
  import Icon from "./Icon.svelte";
  import MergeChecks from "./MergeChecks.svelte";
  import SourceTag from "./SourceTag.svelte";
  import { lineHeader, type MergeLineData, type Row } from "./mergeline";
  import { markKey } from "./pending";
  import { matches } from "./search";
  import type { BeadLookup } from "./graph";

  let { data, search, opened, beads, onopen, ondependencies }: {
    data: MergeLineData;
    search: string;
    opened?: string;
    beads?: BeadLookup;
    onopen: (id: string) => void;
    ondependencies: (id: string) => void;
  } = $props();

  const head = $derived(data.line[0]);
</script>

{#snippet item(row: Row)}
  {@const current = !!data.byID.get(row.id)?.row}
  {@const bead = current ? beads?.get(row.id) : undefined}
  {@const unlocks = bead?.unlocks?.length}
  <li class:hit={current && search.trim() && matches(bead ?? row, search)} class:selected={current && row.id === opened}>
    {#if row.place}
      <span class="place"><span class="sr">Position </span>{row.place}</span>
    {:else}
      <span class="aside-icon"><Icon name="later" size={18} /></span>
    {/if}
    <div class="work">
      <div class="title">
        {#if current}
          <button type="button" data-key={markKey(data.repo, row.id)} aria-expanded={opened === row.id}
            onclick={() => onopen(row.id)}>{row.title || row.id}</button>
        {:else}
          <span>{row.title || row.id}</span>
        {/if}
        <span class="metadata">
          <a href={row.url} target="_blank" rel="noreferrer" aria-label="Open pull request {row.pr} on GitHub">
            {row.pr}<Icon name="external" size={13} />
          </a>
          <SourceTag {bead} />
          {#if unlocks}
            <button type="button" class="related" onclick={() => ondependencies(row.id)}>
              <Icon name="dependencies" size={14} />Unlocks {unlocks}<span class="sr"> · View dependencies of {row.title}</span>
            </button>
          {/if}
        </span>
      </div>
      <MergeChecks {row} />
    </div>
    <div class="next">
      {#if !current}
        <span>From the previous update</span>
      {:else}
        <span class={data.stale ? "past" : row.tone}>{data.stale ? `Last reported · ${row.next}` : row.next}</span>
        {#if data.attention.includes(row) && row.action === "ready"}
          <a href={row.url} target="_blank" rel="noreferrer">Open {row.pr} on GitHub<Icon name="external" size={14} /></a>
        {/if}
        {#if row.reason}<span class="reason">{row.reason}</span>{/if}
        {#if row.place === 1 && data.behind.length}
          <span class="reason">{data.behind.length} {data.behind.length === 1 ? "PR is" : "PRs are"} waiting behind this one.</span>
        {:else if row.waitingFor && head && !data.stale}
          <button type="button" class="blocker" onclick={() => onopen(head.id)}>{head.title || head.id}<Icon name="right" size={14} /></button>
        {/if}
      {/if}
    </div>
  </li>
{/snippet}

<section class="mergeline" id="line-{data.repo}" tabindex="-1" aria-label="Merge line for {data.repo}">
  <header>
    <h3>
      <Icon name="repo" size={18} />{data.repo}
      <span>{data.line.length} in line{data.outside.length ? ` · ${data.outside.length} outside` : ""}</span>
    </h3>
    {#if data.snapshot}<span>{lineHeader(data.snapshot)}</span>{/if}
  </header>
  {#if data.stale}
    <p class="notice"><Icon name="later" />{data.stale}. Merge status may have changed.</p>
  {/if}
  {#if data.held.length}
    <div class="notice held">
      <Icon name="alarm" />
      <div>
        <strong>Merge line on hold</strong>
        <p>The dispatcher couldn’t check
          {#each data.held as id, i (id)}{i ? ", " : ""}<button type="button" onclick={() => onopen(id)}>{id}</button>{/each}.
          The whole line waits until it can.</p>
      </div>
    </div>
  {/if}
  {#if data.line.length}
    <ol aria-label="Merge order" class:paused={data.stale || data.held.length}>{#each data.line as row (row.id)}{@render item(row)}{/each}</ol>
  {/if}
  {#if data.outside.length}
    <h4>Outside the line <span>These PRs don’t block the line.</span></h4>
    <ul>{#each data.outside as row (row.id)}{@render item(row)}{/each}</ul>
  {/if}
  {#if data.pending.length}
    <h4>Awaiting an update <span>No position has been reported yet.</span></h4>
    <ul>
      {#each data.pending as bead (bead.id)}
        <li class:hit={search.trim() && matches(bead, search)} class:selected={opened === bead.id}>
          <span class="aside-icon"><Icon name="later" size={18} /></span>
          <div class="title">
            <button type="button" data-key={markKey(data.repo, bead.id)} aria-expanded={opened === bead.id}
              onclick={() => onopen(bead.id)}>{bead.title || bead.id}</button>
            <SourceTag {bead} />
          </div>
        </li>
      {/each}
    </ul>
  {/if}
</section>

<style>
  .mergeline { background: var(--panel); border: 1px solid var(--line); border-radius: var(--radius-l); box-shadow: var(--shadow-card); overflow-wrap: anywhere; }
  header, h4 { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-2) var(--space-6); padding: var(--space-6) var(--space-8); }
  header { justify-content: space-between; color: var(--muted); font-size: var(--text-s); }
  h3, h4, p, ol, ul { margin: 0; }
  h3 { font-size: var(--text-l); color: var(--ink); font-weight: 650; display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-4); }
  h3 span { color: var(--muted); font-weight: 400; font-size: var(--text-s); }
  h3 :global(svg) { color: var(--muted); }
  h4 { font-size: var(--text-m); font-weight: 600; background: var(--raise); border-top: 1px solid var(--line); }
  h4 span, .reason { color: var(--muted); font-size: var(--text-s); font-weight: 400; }
  .notice { display: flex; align-items: baseline; gap: var(--space-4); padding: var(--space-6) var(--space-8); color: var(--ask); background: color-mix(in srgb, currentColor 7%, var(--panel)); }
  .notice :global(svg) { align-self: flex-start; margin-top: var(--space-1); }
  .held { color: var(--alarm); }
  ol, ul { padding: 0; list-style: none; }
  li { border-top: 1px solid var(--subtle); display: grid; align-items: start; grid-template-columns: 28px minmax(0, 1fr) minmax(0, 33%); gap: var(--space-4) var(--space-7); padding: var(--space-8); }
  li:last-child { border-end-start-radius: var(--radius-l); border-end-end-radius: var(--radius-l); }
  li.hit, li.selected, li:has([data-key]:focus) { background: var(--tint); }
  li.selected { box-shadow: var(--shadow-selected); }
  .place, .aside-icon { width: 28px; height: 28px; display: grid; place-items: center; border-radius: var(--radius-pill); color: var(--muted); font-weight: 600; font-variant-numeric: tabular-nums; }
  .place { background: var(--subtle); }
  ol:not(.paused) li:first-child .place { background: var(--accent); color: var(--on-solid); }
  .work, .next { display: flex; flex-direction: column; align-items: flex-start; gap: var(--space-3); }
  .title, .metadata { display: flex; align-items: center; gap: var(--space-2) var(--space-5); flex-wrap: wrap; }
  button, a { cursor: pointer; font: inherit; color: inherit; text-align: start; border: 0; padding: 0; background: none; overflow-wrap: anywhere; text-underline-offset: 3px; }
  button { font-weight: 600; }
  .held button { text-decoration: underline; }
  .title button { letter-spacing: -0.01em; font-size: var(--text-card); }
  .title .related { display: inline-flex; gap: var(--space-2); align-items: center; color: var(--accent); font-weight: 500; font-size: var(--text-xs); }
  a, .blocker { display: inline-flex; gap: var(--space-2); align-items: center; font-weight: 550; color: var(--accent); font-size: var(--text-s); text-decoration: none; }
  button:hover, a:hover { color: var(--accent); text-decoration: underline; }
  .next { color: var(--muted); font-weight: 550; }
  .next > span:first-child { display: inline-block; border-radius: var(--radius-m); padding: var(--space-1) var(--space-4); font-size: var(--text-s); background: color-mix(in srgb, currentColor 8%, var(--panel)); }
  .ok { color: var(--accent); }
  .ask { color: var(--ask); }
  .alarm { color: var(--alarm); }
  @container (max-width: 760px) {
    li { grid-template-columns: 28px minmax(0, 1fr); gap: var(--space-5); padding: var(--space-7) var(--space-6); }
    .next { grid-column: 2; }
    header, h4, .notice { padding-inline: var(--space-6); }
  }
</style>
