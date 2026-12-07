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

<!-- A tile is the title and one signal: the rest is in the panel. -->
<div
  class="bead tone-{bead.tone ?? 'quiet'}"
  class:needs={bead.needs}
  class:done={bead.column === "done"}
  class:open
  draggable={bead.selectable}
  role="button"
  tabindex="0"
  aria-label="{bead.title}{bead.signal ? `, ${bead.signal}` : ''}"
  onclick={onopen}
  onkeydown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onopen())}
  ondragstart={(e) => {
    e.dataTransfer?.setData("text/plain", bead.id);
    ondragstart();
  }}
  {ondragend}
>
  {#if repo}<span class="repo">{repo}</span>{/if}
  <span class="title">{bead.title}</span>
  {#if bead.signal}<span class="signal">{bead.signal}</span>{/if}
</div>
