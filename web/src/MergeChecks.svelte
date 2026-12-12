<script lang="ts">
  import type { Row } from "./mergeline";
  import Icon from "./Icon.svelte";

  let { row }: { row: Row } = $props();
</script>

<div class="checks">
  {#each row.checks as check (check.text)}
    <span class={check.tone}>
      <Icon name={check.tone === "ok" ? "done" : check.tone === "alarm" ? "alarm" : "later"} size={14} />
      {check.text}
    </span>
  {/each}
</div>

<style>
  .checks { display: flex; flex-wrap: wrap; gap: var(--space-2) var(--space-6); font-size: var(--text-s); color: var(--soft); }
  span { display: flex; align-items: center; gap: var(--space-2); }
  .ok :global(svg) { color: var(--accent); }
  .ask { color: var(--ask); }
  .alarm { color: var(--alarm); }
</style>
