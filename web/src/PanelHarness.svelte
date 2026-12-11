<script lang="ts">
  // Mounts the board's panel the way App does, keyed by its bead, so a test
  // can open, switch, refresh and close it.
  import Panel from "./Panel.svelte";
  import type { Bead } from "./api";
  import type { Step } from "./pending";

  let {
    repo,
    onsaid,
    onmove,
  }: {
    repo: string;
    onsaid: (text: string, bad: boolean) => void;
    onmove: (s: Step) => void;
  } = $props();

  let opened = $state<{ id: string; onBoard?: Bead } | null>(null);

  export function open(id: string, onBoard?: Bead) {
    opened = { id, onBoard };
  }
  // A board snapshot with the open bead as given.
  export function refresh(onBoard?: Bead) {
    if (opened) opened = { ...opened, onBoard };
  }
  export function close() {
    opened = null;
  }
</script>

{#if opened}
  {@const o = opened}
  {#key o.id}
    <Panel {repo} id={o.id} onBoard={o.onBoard} beads={undefined} onopen={open} onclose={close} {onsaid} {onmove} />
  {/key}
{/if}
