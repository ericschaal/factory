<script lang="ts">
  import type { Snippet } from "svelte";
  import type { HTMLButtonAttributes } from "svelte/elements";

  let {
    variant = "primary",
    loading = false,
    disabled = false,
    element = $bindable(),
    children,
    class: classes,
    type = "button",
    "aria-busy": ariaBusy,
    "aria-label": ariaLabel,
    "aria-labelledby": labelledBy,
    ...rest
  }: HTMLButtonAttributes & {
    variant?: "primary" | "secondary" | "quiet" | "danger";
    loading?: boolean;
    element?: HTMLButtonElement;
    children: Snippet;
  } = $props();

  const labelId = $props.id();
</script>

<button
  {...rest}
  bind:this={element}
  {type}
  class={[`is-${variant}`, classes]}
  class:loading
  disabled={disabled || loading}
  aria-busy={loading ? true : ariaBusy}
  aria-label={ariaLabel}
  aria-labelledby={labelledBy ?? (loading && !ariaLabel ? labelId : undefined)}
>
  <span class="btn-label" id={labelId}>{@render children()}</span>
  {#if loading}<span class="spinner" aria-hidden="true"><span class="spin"></span></span>{/if}
</button>

<style>
  @layer {
    button, :global(button.is-secondary) { font: inherit; border: 1px solid var(--accent); background: var(--accent); color: white; border-radius: 6px; padding: 5px 14px; min-height: 30px; cursor: pointer; display: inline-flex; align-items: center; gap: 6px; }
    button:hover:not(:disabled), :global(button.is-secondary:hover:not(:disabled)) { filter: brightness(1.08); }
    button:disabled, :global(button.is-secondary:disabled) { opacity: 0.55; cursor: default; }
    :global(button.is-secondary) { background: none; color: var(--accent); }
    button.is-quiet { background: none; border: none; color: var(--muted); padding: 4px 6px; min-height: 28px; }
    button.is-quiet:hover:not(:disabled) { color: var(--ink); filter: none; }
    button.is-danger { background: var(--alarm); border-color: var(--alarm); }
    button.loading { position: relative; }
    .btn-label { display: contents; }
    .loading .btn-label { visibility: hidden; }
    .spinner { position: absolute; inset: 0; display: grid; place-items: center; }
  }
</style>
