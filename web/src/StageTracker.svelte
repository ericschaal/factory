<script lang="ts">
  import type { Tracker } from "./graph";

  let { tracker }: { tracker: Tracker } = $props();
</script>

<div class="tracker" role="img" aria-label={tracker.label}>
  <div class="stages">
    {#each tracker.steps as step (step.key)}
      <span class="step" class:done={step.done} class:now={step.current}>
        <span class="bar"></span>
        <span class="step-label">
          {step.label}
          {#if step.key === "review" && tracker.dots.length}
            <span class="round-dots" aria-hidden="true">
              {#each tracker.dots as dot, i (i)}
                <span class="round-dot" class:changes={dot === "changes"}></span>
              {/each}
            </span>
          {/if}
        </span>
      </span>
    {/each}
  </div>
  {#if tracker.rework}
    <div class="rework"><span aria-hidden="true">↻</span> {tracker.rework}</div>
  {/if}
</div>
