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
    button, :global(button.is-secondary) {
      font: inherit;
      font-weight: 550;
      border: 1px solid transparent;
      background: var(--accent);
      color: var(--on-solid);
      border-radius: var(--radius-m);
      padding: var(--space-3) var(--space-6);
      min-height: 34px;
      cursor: pointer;
      display: inline-flex;
      align-items: center;
      justify-content: center;
      gap: var(--space-3);
    }
    button:hover:not(:disabled) { filter: brightness(0.92); }
    button:active:not(:disabled) { filter: brightness(0.84); }
    button:disabled, :global(button.is-secondary:disabled) { opacity: 0.55; cursor: default; }
    :global(button.is-secondary) { background: var(--panel); color: var(--accent); border-color: var(--line); box-shadow: var(--shadow-card); }
    :global(button.is-secondary:hover:not(:disabled)) { border-color: var(--accent); background: var(--tint); filter: none; }
    :global(button.is-secondary:active:not(:disabled)) { background: var(--press); }
    button.is-quiet { background: none; border: none; color: var(--muted); padding: var(--space-2) var(--space-4); min-height: 32px; }
    button.is-quiet:hover:not(:disabled) { color: var(--ink); background: var(--subtle); filter: none; }
    button.is-quiet:active:not(:disabled) { color: var(--ink); background: var(--press); filter: none; }
    button.is-danger { background: var(--alarm); border-color: var(--alarm); }
    button.loading { position: relative; }
    .btn-label { display: contents; }
    .loading .btn-label { visibility: hidden; }
    .spinner { position: absolute; inset: 0; display: grid; place-items: center; }
    @media (pointer: coarse) {
      button, :global(button.is-secondary), button.is-quiet { min-height: 42px; }
    }
  }
</style>
