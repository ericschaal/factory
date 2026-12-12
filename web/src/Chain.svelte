<script lang="ts">
  import { tick } from "svelte";
  import Icon from "./Icon.svelte";
  import type { Ref } from "./api";
  import { prLabel } from "./card";
  import { workStatus } from "./dependencies";
  import type { BeadLookup, Chain, ChainStep } from "./graph";
  import type { MergeLineData } from "./mergeline";

  let { chain, waitsOn, beads, merges, onopen, onshow }: {
    chain: Chain;
    waitsOn: Ref[];
    beads?: BeadLookup;
    merges?: MergeLineData;
    onopen: (id: string) => void;
    onshow?: () => void;
  } = $props();

  const direct = $derived(new Set(waitsOn.map((r) => r.id)));
  const before = $derived(chain.up.filter((s) => !direct.has(s.id)));
  const waiting = $derived(chain.up.filter((s) => direct.has(s.id)));
  let expanded = $state<string[]>([]);
  let section = $state<HTMLElement>();
  const limit = 4;
  async function expand(label: string, first: ChainStep) {
    expanded.push(label);
    await tick();
    Array.from(section?.querySelectorAll("button") ?? []).find((b) => b.dataset.id === first.id)?.focus();
  }
</script>

{#snippet group(label: string, steps: ChainStep[])}
  {@const more = steps.length > limit && !expanded.includes(label)}
  <ul aria-label={label}>
    {#each more ? steps.slice(0, limit) : steps as step (step.id)}
      {@const b = beads?.get(step.id)}
      {@const state = workStatus(b, merges?.byID.get(step.id))}
      {@const other = b?.waitsOn?.filter((r) => r.id !== chain.self.id).length}
      {@const pr = b?.pr && prLabel(b.pr)}
      <li>
        <button type="button" class="step" data-id={step.id} onclick={() => onopen(step.id)} title={step.id}>
          <span class="title">{step.title}</span>
          <span class="info">
            {#if pr}<span>{pr}</span>{/if}
            <span class={state.tone}>{b ? state.text : step.state || state.text}</span>
            {#if other}<span>Waits on {other}{steps === chain.down ? " more" : ""}</span>{/if}
          </span>
          <Icon name="right" />
        </button>
      </li>
    {/each}
  </ul>
  {#if more}
    <button class="more" type="button" onclick={() => expand(label, steps[limit])}>
      Show {steps.length - limit} more<Icon name="down" size={14} />
    </button>
  {/if}
{/snippet}

<section class="chain" aria-label="Dependencies" bind:this={section}>
  <header>
    <h3><Icon name="dependencies" size={18} />Dependencies</h3>
    {#if onshow}
      <button type="button" class="show" onclick={onshow}>View all<Icon name="right" size={14} /></button>
    {/if}
  </header>
  {#if waiting.length}
    <h4>Waits on <span>{waiting.length}</span></h4>
    {@render group("Waits on", waiting)}
  {/if}
  {#if before.length}
    <details>
      <summary>Earlier prerequisites ({before.length})</summary>
      {@render group("Earlier prerequisites", before)}
    </details>
  {/if}
  {#if chain.down.length}
    <h4>Unlocks <span>{chain.down.length}</span></h4>
    {@render group("Unlocks", chain.down)}
  {/if}
</section>

<style>
  .chain { border-top: 1px solid var(--line); padding-top: var(--space-6); }
  header, h3, button { display: flex; align-items: center; gap: var(--space-3); }
  header { justify-content: space-between; }
  h3 { font-weight: 600; font-size: var(--text-card); margin: 0; }
  .chain h4, summary { margin: var(--space-5) 0 var(--space-3); font-weight: 500; font-size: var(--text-s); text-transform: none; letter-spacing: 0; color: var(--muted); }
  .chain h4 span { font-variant-numeric: tabular-nums; }
  .chain ul { list-style: none; padding: 0; margin: 0; display: flex; flex-direction: column; gap: var(--space-2); }
  button { font: inherit; background: none; border: 0; color: var(--accent); cursor: pointer; font-size: var(--text-s); min-height: 28px; font-weight: 550; padding: 0; text-align: start; }
  button:hover, summary:hover { text-decoration: underline; text-underline-offset: 3px; }
  button.step { display: grid; width: 100%; gap: var(--space-1) var(--space-4); grid-template-columns: minmax(0, 1fr) auto; color: var(--ink); background: var(--raise); border: 1px solid var(--line); border-radius: var(--radius-m); padding: var(--space-4) var(--space-5); overflow-wrap: anywhere; }
  button.step:hover { border-color: var(--accent); color: var(--accent); text-decoration: none; }
  .step :global(> svg) { grid-row: 1 / 3; grid-column: 2; color: var(--muted); }
  .info { display: flex; gap: var(--space-2) var(--space-4); color: var(--muted); flex-wrap: wrap; font-size: var(--text-xs); font-weight: 450; }
  .attention { color: var(--alarm); }
  .waiting { color: var(--ask); }
  .active { color: var(--accent); }
  .more { margin-top: var(--space-2); }
</style>
