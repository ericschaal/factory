<script lang="ts">
  import type { Bead } from "./api";

  let {
    bead,
    repo,
    open,
    ondragstart,
    ondragend,
    onopen,
  }: {
    bead: Bead;
    repo: string;
    open: boolean;
    ondragstart: () => void;
    ondragend: () => void;
    onopen: () => void;
  } = $props();
</script>

<div
  class="bead"
  class:ready={bead.selectable}
  class:waiting={bead.waiting}
  class:open
  draggable={bead.selectable}
  role="button"
  tabindex="0"
  aria-label="{bead.id}: {bead.title}"
  onclick={onopen}
  onkeydown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onopen())}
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
    {#if bead.column === "backlog" && !bead.ready}<span title="Filed for more planning">planning</span>{/if}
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
  {#if bead.notWhy}<p class="muted">Can't select: {bead.notWhy}</p>{/if}
</div>
