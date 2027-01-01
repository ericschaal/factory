<script lang="ts">
  import { dropMany, type Bead, type DropTarget, type Result } from "./api";
  import Button from "./Button.svelte";
  import Confirm from "./Confirm.svelte";

  let { onstart, onresult }: {
    onstart: (targets: DropTarget[]) => void;
    onresult: (targets: DropTarget[], result: Result) => void;
  } = $props();

  let confirming = $state(false);
  let busy = $state(false);
  let error = $state("");
  let button = $state<HTMLButtonElement>();

  export { controls };

  export function reset() {
    confirming = false;
  }

  type Item = { repo: string; bead: Bead };

  async function drop(stale: Item[]) {
    const targets = stale.map(({ repo, bead }) => ({ repo, id: bead.id, seen: bead.seen ?? "" }));
    busy = true;
    error = "";
    onstart(targets);
    let res: Result;
    try {
      res = await dropMany(targets);
    } catch (e) {
      res = { error: String(e) };
    }
    error = res.error ?? (res.failed?.length || res.skipped?.length ? res.message ?? "" : "");
    busy = false;
    if (!error) reset();
    onresult(targets, res);
  }
</script>

{#snippet controls(stale: Item[])}
  {@const n = stale.length}
  <div class="stale">
    {#if confirming}
      <Confirm
        message={`This drops ${n} ${n === 1 ? "bead" : "beads"} untouched for 2 weeks. Reopen them in bd to bring them back.`}
        label={`Drop ${n}`}
        loading={busy}
        {error}
        onconfirm={() => drop(stale)}
        oncancel={reset}
        opener={() => button}
      />
    {:else}
      <Button variant="quiet" bind:element={button} disabled={busy} onclick={() => { error = ""; confirming = true; }}>Drop {n} untouched for 2 weeks</Button>
    {/if}
  </div>
{/snippet}
