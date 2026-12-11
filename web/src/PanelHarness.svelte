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

  let opened = $state<{ id: string; onBoard?: Bead; others: Bead[] } | null>(null);
  // The board's lookup: the open bead's entry and the others on the board.
  const beads = $derived(opened && new Map([...opened.others, ...(opened.onBoard ? [opened.onBoard] : [])].map((b) => [b.id, b])));

  export function open(id: string, onBoard?: Bead, others: Bead[] = []) {
    opened = { id, onBoard, others };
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
    <Panel {repo} id={o.id} onBoard={o.onBoard} beads={beads ?? undefined} mark={undefined} onopen={open} onclose={close} {onsaid} {onmove} />
  {/key}
{/if}
