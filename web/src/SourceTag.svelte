<script lang="ts">
  import type { Bead } from "./api";
  import { beadSource } from "./card";

  let { bead, control }: { bead?: Bead; control?: string } = $props();
  const source = $derived(bead && beadSource(bead));
</script>

{#if source}
  {#if control}
    <label class="source-tag" for={control} title={source.line}>{source.tag}</label>
    <span hidden id="{control}-source">{source.line}</span>
  {:else}
    <span class="source-tag" title={source.line}>{source.tag}</span>
  {/if}
{/if}

<style>
  .source-tag {
    display: inline-block;
    color: var(--soft);
    background: var(--subtle);
    border-radius: var(--radius-s);
    padding: 0 var(--space-3);
    font-size: var(--text-xs);
    font-weight: 500;
    line-height: 1.5;
    white-space: nowrap;
  }
  label { position: relative; cursor: pointer; }
  label:hover { color: var(--accent); background: var(--on-hover); }
</style>
