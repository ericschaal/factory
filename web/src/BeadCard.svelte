<script lang="ts">
  import type { Bead } from "./api";
  import { waitsOnText, type Relation } from "./graph";

  let {
    bead,
    repo,
    open,
    pending = false,
    next = false,
    relation = "",
    ondragstart,
    ondragend,
    onopen,
    onhover,
  }: {
    bead: Bead;
    repo: string;
    open: boolean;
    // A select is out for it.
    pending?: boolean;
    next?: boolean;
    relation?: Relation;
    ondragstart: () => void;
    ondragend: () => void;
    onopen: () => void;
    onhover: (on: boolean) => void;
  } = $props();

  const backlog = $derived(bead.column === "backlog" && !pending);
  const waitsOn = $derived(bead.waitsOn ?? []);
  const unlocks = $derived(bead.unlocks ?? []);
  const waits = $derived(waitsOnText(waitsOn));
  const blocked = $derived(backlog && waitsOn.length > 0);
  const ariaLabel = $derived(
    [
      bead.title,
      bead.signal,
      next ? "Next" : "",
      backlog && unlocks.length ? `Unlocks ${unlocks.length}` : "",
      blocked ? `${waits.lead}${waits.more > 0 ? ` +${waits.more}` : ""}` : "",
    ]
      .filter(Boolean)
      .join(", "),
  );
</script>

<!-- A tile is the title, one signal and its dependency cues: the rest is in the panel. -->
<div
  class="bead tone-{bead.tone ?? 'quiet'}"
  class:needs={bead.needs}
  class:done={bead.column === "done"}
  class:open
  class:pending
  class:blocked
  class:focus={relation === "focus"}
  class:related={relation === "waits" || relation === "unlocks"}
  class:related-waits={relation === "waits"}
  class:related-unlocks={relation === "unlocks"}
  class:dim={relation === "dim"}
  aria-busy={pending}
  draggable={bead.selectable && !bead.toApprove?.length && !pending}
  role="button"
  tabindex="0"
  aria-label={ariaLabel}
  onclick={onopen}
  onkeydown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onopen())}
  onmouseenter={() => onhover(true)}
  onmouseleave={() => onhover(false)}
  ondragstart={(e) => {
    e.dataTransfer?.setData("text/plain", bead.id);
    ondragstart();
  }}
  {ondragend}
>
  {#if repo}<span class="repo">{repo}</span>{/if}
  <span class="title">{bead.title}</span>
  {#if pending}
    <span class="signal"><span class="spin" aria-hidden="true"></span>Selecting…</span>
  {:else if bead.signal || next || (backlog && unlocks.length)}
    <span class="foot">
      {#if bead.signal}<span class="signal">{bead.signal}</span>{/if}
      {#if next}<span class="next">Next</span>{/if}
      {#if backlog && unlocks.length}<span class="dep unlocks">Unlocks {unlocks.length}</span>{/if}
    </span>
  {/if}
  {#if blocked}
    <span class="dep waits" title={waitsOn.map((r) => r.title || r.id).join(", ")}>
      <span class="trunc">{waits.lead}</span>{#if waits.more > 0}<span class="more-deps">+{waits.more}</span>{/if}
    </span>
  {/if}
</div>
