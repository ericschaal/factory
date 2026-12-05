<script lang="ts">
  import type { Bead } from "./api";

  let {
    bead,
    repo,
    ondragstart,
    ondragend,
    onselect,
    ondrop,
  }: {
    bead: Bead;
    repo: string;
    ondragstart: () => void;
    ondragend: () => void;
    onselect: () => void;
    ondrop: () => void;
  } = $props();

  const droppable = $derived(bead.column !== "done" && !bead.dropping);
</script>

<article
  class="bead"
  class:ready={bead.selectable}
  class:waiting={bead.waiting}
  draggable={bead.selectable}
  ondragstart={(e) => {
    e.dataTransfer?.setData("text/plain", bead.id);
    ondragstart();
  }}
  {ondragend}
>
  <div class="meta">
    <span class="id">{repo ? `${repo} · ` : ""}{bead.id}</span>
    <span>P{bead.priority}</span>
    {#if bead.size}<span>{bead.size}</span>{/if}
    {#if bead.type !== "task"}<span>{bead.type}</span>{/if}
  </div>
  <p class="title">{bead.title}</p>
  {#if bead.risks?.length}
    <ul class="risks" aria-label="Risks selecting it allows">
      {#each bead.risks as r (r)}<li>It {r}</li>{/each}
    </ul>
  {/if}
  {#if bead.waiting}<p class="flag">Waits for your answer</p>{/if}
  {#if bead.dropping}<p class="flag">Being dropped</p>{/if}
  {#if bead.holder}<p class="muted">Held by {bead.holder}</p>{/if}
  {#if bead.column === "backlog" && !bead.ready}<p class="muted">Filed for more planning</p>{/if}
  {#if bead.notWhy}<p class="muted">Can't select: {bead.notWhy}</p>{/if}
  {#if bead.selectable || droppable}
    <div class="actions">
      {#if bead.selectable}<button onclick={onselect}>Select</button>{/if}
      {#if droppable}<button class="link" onclick={ondrop}>Drop</button>{/if}
    </div>
  {/if}
</article>
