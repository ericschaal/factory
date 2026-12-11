<script lang="ts">
  import { onMount, tick } from "svelte";
  import Button from "./Button.svelte";

  let {
    message,
    label,
    loading = false,
    disabled = false,
    confirmDisabled = false,
    error = "",
    onconfirm,
    oncancel,
    opener,
  }: {
    message: string;
    label: string;
    loading?: boolean;
    disabled?: boolean;
    confirmDisabled?: boolean;
    error?: string;
    onconfirm: () => void;
    oncancel: () => void;
    opener: () => HTMLButtonElement | undefined;
  } = $props();

  let button = $state<HTMLButtonElement>();
  onMount(() => button?.focus());

  export async function cancel() {
    if (loading || disabled) return;
    oncancel();
    await tick();
    opener()?.focus();
  }

  function keydown(event: KeyboardEvent) {
    if (event.key !== "Escape" || event.repeat) return;
    event.stopPropagation();
    void cancel();
  }
</script>

<div class="confirm" role="group" aria-label={label}>
  <p>{message}</p>
  {#if error}<p class="bad" role="alert">{error}</p>{/if}
  <div class="buttons">
    <Button variant="danger" bind:element={button} {loading} disabled={disabled || confirmDisabled} onkeydown={keydown} onclick={onconfirm}>{label}</Button>
    <Button variant="quiet" disabled={loading || disabled} onkeydown={keydown} onclick={cancel}>Keep it</Button>
  </div>
</div>

<style>
  .confirm { display: flex; flex-direction: column; gap: var(--space-3); }
  p { margin: 0; }
  .buttons { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-4); }
</style>
