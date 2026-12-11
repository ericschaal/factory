<script lang="ts">
  import { tick } from "svelte";
  import { foldChain, type Chain, type ChainStep } from "./graph";

  let { chain, onopen }: { chain: Chain; onopen: (id: string) => void } = $props();

  let open = $state(false);
  let list = $state<HTMLOListElement>();

  // Expanding removes the fold's button, so focus moves on to the first bead
  // it held.
  async function expand(first: ChainStep) {
    open = true;
    await tick();
    Array.from(list?.querySelectorAll("button") ?? []).find((b) => b.dataset.id === first.id)?.focus();
  }
  const steps = $derived([...chain.up, chain.self, ...chain.down]);
  const shown = $derived(open ? steps.map((step) => ({ step })) : foldChain(steps, chain.self));
</script>

{#snippet item(s: ChainStep)}
  {#if s === chain.self}
    <span class="step self" aria-current="true" title={s.id}>
      <span class="trunc">{s.title}</span>{#if s.state} <span class="relation-tag">{s.state}</span>{/if}
    </span>
  {:else}
    <button class="step" type="button" data-id={s.id} onclick={() => onopen(s.id)} title={s.id}>
      <span class="trunc">{s.title}</span>{#if s.state} <span class="relation-tag">{s.state}</span>{/if}
    </button>
  {/if}
{/snippet}

<section class="chain" aria-label="Chain">
  <span class="label">Chain</span>
  <ol bind:this={list}>
    {#each shown as f, i (i)}
      <li>
        {#if "step" in f}
          {@render item(f.step)}
        {:else}
          <button class="step more" type="button" onclick={() => expand(f.more[0])}>{f.more.length} more</button>
        {/if}
      </li>
    {/each}
  </ol>
</section>

<style>
  .chain { display: flex; flex-direction: column; gap: var(--space-2); }
  ol { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: var(--space-4); }
  li { position: relative; padding-inline-start: var(--space-7); }
  /* A dot on each step, joined to the next by a line. */
  li::before { content: ""; position: absolute; z-index: 1; left: var(--space-2); top: 50%; width: var(--space-3); height: var(--space-3); margin-top: calc(var(--space-3) / -2); border-radius: var(--radius-pill); background: var(--hover-line); }
  li::after { content: ""; position: absolute; left: calc(var(--space-2) + var(--space-3) / 2 - 1px); top: 0; bottom: calc(-1 * var(--space-4)); width: 2px; background: var(--line); }
  li:first-child::after { top: 50%; }
  li:last-child::after { bottom: 50%; }
  li:has(.self)::before { background: var(--accent); }
  .step { font: inherit; display: inline-flex; align-items: center; gap: var(--space-3); max-width: 100%; min-height: 26px; padding: var(--space-1) var(--space-5); border: 1px solid var(--line); border-radius: var(--radius-pill); background: var(--panel); color: var(--soft); font-size: var(--text-s); }
  button.step { cursor: pointer; }
  button.step:hover { border-color: var(--accent); color: var(--ink); }
  button.step:active { background: var(--press); }
  .self { border-color: var(--accent); background: var(--on-hover); color: var(--ink); font-weight: 600; }
  .more { color: var(--muted); border-style: dashed; }
</style>
