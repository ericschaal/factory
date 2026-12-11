<script lang="ts">
  import type { Option } from "./api";
  import { selected, type Own } from "./choices";
  import { markdown } from "./markdown";

  let {
    options,
    pick,
    value = $bindable(),
    text = $bindable(""),
    name,
    own = "none",
    compact = false,
    disabled = false,
    legend = "",
  }: {
    options: Option[];
    // The recommended option's letter.
    pick: string;
    // The lead's pick, a letter or "own"; unset leaves the recommended one.
    value?: string;
    // The lead's words when they pick Something else and own is "text".
    text?: string;
    name: string;
    own?: Own;
    // The card's smaller rows.
    compact?: boolean;
    disabled?: boolean;
    // The question, shown above the rows; without it they are labelled for
    // screen readers only.
    legend?: string;
  } = $props();

  const current = $derived(selected(value, pick, own));
</script>

<fieldset class="choices" class:compact {disabled}>
  {#if legend}<legend>{@html markdown(legend, true)}</legend>{:else}<legend class="sr">Your answer</legend>{/if}
  {#each options as o (o.letter)}
    <label class="option" class:on={current === o.letter}>
      <input type="radio" {name} checked={current === o.letter} onchange={() => (value = o.letter)} />
      <span>
        <span class="head"><span class="choice">{@html markdown(o.choice, true)}</span>{#if o.letter === pick}<span class="rec">Recommended</span>{/if}</span>
        <span class="why">{@html markdown(o.consequence, true)}{o.waits ? " It keeps waiting for you." : ""}</span>
      </span>
    </label>
  {/each}
  {#if own === "text"}
    <label class="option" class:on={current === "own"}>
      <input type="radio" {name} checked={current === "own"} onchange={() => (value = "own")} />
      <span class="choice">Something else</span>
    </label>
    {#if current === "own"}<textarea rows="3" bind:value={text} placeholder="Say what to do instead"></textarea>{/if}
  {:else if typeof own === "function"}
    <button type="button" class="option" onclick={own}><span class="choice">Something else…</span></button>
  {/if}
</fieldset>

<style>
  .choices { border: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: var(--space-3); }
  legend { font-weight: 600; margin-bottom: var(--space-3); padding: 0; }
  .option { display: flex; align-items: flex-start; gap: var(--space-4); color: var(--ink); border: 1px solid var(--line); border-radius: var(--radius-m); padding: var(--space-4) var(--space-5); cursor: pointer; background: var(--panel); font: inherit; text-align: start; }
  .option input { margin: var(--space-2) 0 0; accent-color: var(--accent); }
  .option.on { border-color: var(--accent); }
  .option:hover { border-color: var(--hover-line); }
  .option.on:hover { border-color: var(--accent); background: var(--on-hover); }
  .option:active, .option.on:active { background: var(--press); }
  .option > span { display: flex; flex-direction: column; }
  .head { display: flex; align-items: baseline; flex-wrap: wrap; gap: 0 var(--space-4); }
  .choice { font-weight: 500; }
  .rec { color: var(--accent); font-size: var(--text-xs); font-weight: 500; }
  .why { color: var(--muted); font-size: var(--text-s); }
  .compact { gap: var(--space-2); }
  .compact .option { gap: var(--space-3); padding: var(--space-2) var(--space-4); border-radius: var(--radius-s); }
  .compact .option input { margin: var(--space-1) 0 0; }
  .compact .why { font-size: var(--text-xs); }
  textarea { font: inherit; width: 100%; box-sizing: border-box; border: 1px solid var(--line); border-radius: var(--radius-m); padding: var(--space-4) var(--space-5); background: var(--panel); color: var(--ink); resize: vertical; }
  .option:disabled, fieldset:disabled .option { cursor: default; }
</style>
