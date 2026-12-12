<script lang="ts">
  import Icon from "./Icon.svelte";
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
        <span class="head"><span class="choice">{@html markdown(o.choice, true)}</span>{#if o.letter === pick}<span class="rec"><Icon name="check" size={13} />Recommended</span>{/if}</span>
        <span class="why">{@html markdown(o.consequence, true)}{o.waits ? " It keeps waiting for you." : ""}</span>
      </span>
    </label>
  {/each}
  {#if own === "text"}
    <label class="option" class:on={current === "own"}>
      <input type="radio" {name} checked={current === "own"} onchange={() => (value = "own")} />
      <span class="choice">Something else</span>
    </label>
    {#if current === "own"}
      <textarea rows="3" name="{name}-text" aria-label="Your answer" bind:value={text} placeholder="Say what to do instead…"></textarea>
    {/if}
  {/if}
</fieldset>

<style>
  .choices { border: none; margin: 0; padding: 0; min-width: 0; display: flex; flex-direction: column; gap: var(--space-4); }
  legend { font-weight: 600; margin-bottom: var(--space-5); padding: 0; max-width: 100%; }
  .option { display: flex; align-items: flex-start; gap: var(--space-5); color: var(--ink); border: 1px solid var(--line); border-radius: var(--radius-m); padding: var(--space-5) var(--space-6); cursor: pointer; background: var(--panel); }
  .option input { flex: none; width: 16px; height: 16px; margin: var(--space-1) 0 0; accent-color: var(--accent); }
  .option.on { border-color: var(--accent); background: var(--tint); }
  .option:not(.on):hover { border-color: var(--hover-line); }
  .option.on:hover { background: var(--on-hover); }
  .option:has(:focus-visible) { outline: 2px solid var(--accent); outline-offset: 2px; }
  .option > span { display: flex; flex-direction: column; min-width: 0; gap: var(--space-1); }
  .head { display: flex; align-items: baseline; flex-wrap: wrap; gap: 0 var(--space-5); }
  .choice { font-weight: 600; }
  .rec { display: inline-flex; align-items: center; gap: var(--space-1); color: var(--accent); font-size: var(--text-xs); font-weight: 550; }
  .why { color: var(--muted); font-size: var(--text-s); }
  .compact .option { padding-block: var(--space-4); }
  .compact legend { font-weight: 500; }
  fieldset:disabled .option { cursor: default; }
</style>
