<script lang="ts">
  import type { Bead } from "./api";
  import { waitsOnText, type Relation } from "./graph";

  let {
    bead,
    repo,
    open,
    relation = "",
    onopen,
    onhover,
  }: {
    bead: Bead;
    repo: string;
    open: boolean;
    relation?: Relation;
    onopen: () => void;
    onhover: (on: boolean) => void;
  } = $props();

  // Not queued yet: what it unlocks and waits on matters for what comes next.
  const waiting = $derived(["needs-you", "shaping", "later", "queued"].includes(bead.column));
  const waitsOn = $derived(bead.waitsOn ?? []);
  const unlocks = $derived(bead.unlocks ?? []);
  const waits = $derived(waitsOnText(waitsOn));
  const blocked = $derived(waiting && waitsOn.length > 0);
  const ariaLabel = $derived(
    [
      bead.title,
      bead.signal,
      waiting && unlocks.length ? `Unlocks ${unlocks.length}` : "",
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
  class:blocked
  class:focus={relation === "focus"}
  class:related={relation === "waits" || relation === "unlocks"}
  class:related-waits={relation === "waits"}
  class:related-unlocks={relation === "unlocks"}
  class:dim={relation === "dim"}
  role="button"
  tabindex="0"
  aria-label={ariaLabel}
  onclick={onopen}
  onkeydown={(e) => (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onopen())}
  onmouseenter={() => onhover(true)}
  onmouseleave={() => onhover(false)}
>
  {#if repo}<span class="repo">{repo}</span>{/if}
  <span class="title">{bead.title}</span>
  {#if bead.signal || (waiting && unlocks.length)}
    <span class="foot">
      {#if bead.signal}<span class="signal">{bead.signal}</span>{/if}
      {#if waiting && unlocks.length}<span class="dep unlocks">Unlocks {unlocks.length}</span>{/if}
    </span>
  {/if}
  {#if blocked}
    <span class="dep waits" title={waitsOn.map((r) => r.title || r.id).join(", ")}>
      <span class="trunc">{waits.lead}</span>{#if waits.more > 0}<span class="more-deps">+{waits.more}</span>{/if}
    </span>
  {/if}
</div>
