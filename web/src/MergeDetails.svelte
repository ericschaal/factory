<script lang="ts">
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";
  import MergeChecks from "./MergeChecks.svelte";
  import { mergeSignal, type MergeLineData, type Row } from "./mergeline";

  let { id, data, onopen, onshow }: {
    id: string;
    data?: MergeLineData;
    onopen: (id: string) => void;
    onshow?: () => void;
  } = $props();

  const info = $derived(data?.byID.get(id));
  const row = $derived(info?.row);
  const ahead = $derived(row?.waitingFor && !info?.stale ? data?.byID.get(row.waitingFor.id)?.row : undefined);
</script>

{#snippet related(pr: Row, showStatus = false)}
  <button type="button" class="related" onclick={() => onopen(pr.id)}>
    <span>{pr.pr} · {pr.title || pr.id}</span>
    {#if showStatus}<span class="why">{pr.next}</span>{/if}
    <Icon name="right" />
  </button>
{/snippet}

<section class="act merge-detail" aria-label="Merge status">
  <header>
    <h3>
      <Icon name="merge" size={18} />
      {#if row?.place}#{row.place} in line{:else if row}Outside the line{:else}Merge line{/if}
    </h3>
    {#if onshow}
      <Button class="inline-link" onclick={onshow}>View merge line</Button>
    {/if}
  </header>
  <p role="status">{mergeSignal(info)}</p>
  {#if info?.stale && row}<p class="why">Last reported step · {row.next}</p>{/if}
  {#if row?.reason}<p class="why">{row.reason}</p>{/if}
  {#if info?.held.length && (!row || row.place)}
    <p class="why">The dispatcher couldn’t check {info.held.join(", ")}.</p>
  {/if}
  {#if row}<MergeChecks {row} />{/if}
  {#if ahead}
    {@render related(ahead, true)}
  {:else if row?.place === 1 && data?.behind.length}
    <details>
      <summary>{data.behind.length} {data.behind.length === 1 ? "PR waiting" : "PRs waiting"} behind this one</summary>
      {#each data.behind as pr (pr.id)}{@render related(pr)}{/each}
    </details>
  {/if}
</section>

<style>
  header { display: flex; align-items: center; flex-wrap: wrap; justify-content: space-between; gap: var(--space-4); }
  header :global(.inline-link) { color: var(--accent); font-size: var(--text-s); min-height: 24px; }
  .related { width: 100%; display: grid; align-items: center; grid-template-columns: minmax(0, 1fr) auto; gap: var(--space-2) var(--space-4); background: var(--panel); border: 1px solid var(--line); border-radius: var(--radius-m); padding: var(--space-4) var(--space-5); text-align: start; font: inherit; font-size: var(--text-s); font-weight: 550; color: var(--accent); cursor: pointer; overflow-wrap: anywhere; }
  .related:hover { border-color: var(--accent); }
  .related :global(svg) { grid-row: 1 / 3; grid-column: 2; }
  .related .why { font-weight: 400; }
  summary { font-size: var(--text-s); }
  details .related { margin-top: var(--space-3); }
</style>
