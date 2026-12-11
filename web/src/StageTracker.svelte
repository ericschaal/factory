<script lang="ts">
  import type { Tracker } from "./graph";

  let { tracker }: { tracker: Tracker } = $props();
</script>

<div class="tracker" role="img" aria-label={tracker.label}>
  <div class="stages">
    {#each tracker.steps as step (step.key)}
      <span class="step" class:done={step.done} class:now={step.current}>
        <span class="bar"></span>
        <span class="step-label">{step.label}</span>
      </span>
    {/each}
  </div>
</div>
