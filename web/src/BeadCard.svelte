<script lang="ts">
  import type { Bead } from "./api";
  import { prLabel } from "./card";
  import { buildStages, stageIndex, waitsOnText, type Relation } from "./graph";
  import { label, type Mark } from "./pending";

  let {
    bead,
    repo,
    cardKey,
    open,
    relation = "",
    mark,
    onopen,
    onhover,
  }: {
    bead: Bead;
    repo: string;
    // Finds the card again when the panel it opened closes.
    cardKey: string;
    open: boolean;
    relation?: Relation;
    // The lead's move on it, until the board shows it.
    mark?: Mark;
    onopen: () => void;
    onhover: (on: boolean) => void;
  } = $props();

  // Not queued yet: what it unlocks and waits on matters for what comes next.
  const marked = $derived(mark ? label(mark) : null);
  const signal = $derived(marked?.text ?? bead.signal);
  const waiting = $derived(["needs-you", "shaping", "later", "queued"].includes(bead.column));
  const done = $derived(bead.column === "done");
  const stage = $derived(bead.column === "building" ? stageIndex(bead.stage) : -1);
  const pr = $derived(bead.column === "building" ? bead.pr : undefined);
  const pullNumber = $derived(pr ? prLabel(pr) : undefined);
  const waitsOn = $derived(bead.waitsOn ?? []);
  const unlocks = $derived(bead.unlocks ?? []);
  const waits = $derived(waitsOnText(waitsOn));
  const blocked = $derived(waiting && waitsOn.length > 0);
  const meta = $derived(done ? "" : bead.goal ? `P${bead.priority} · ${bead.goal}` : `P${bead.priority}`);
  const ariaLabel = $derived(
    [
      bead.column === "queued" && bead.place ? `#${bead.place}` : "",
      bead.title,
      meta,
      signal,
      stage >= 0 ? `Stage: ${buildStages[stage].label}` : "",
      waiting && unlocks.length ? `Unlocks ${unlocks.length}` : "",
      blocked ? `${waits.lead}${waits.more > 0 ? ` +${waits.more}` : ""}` : "",
    ]
      .filter(Boolean)
      .join(", "),
  );
</script>

<!-- A tile is the title, its priority and goal, one signal, its build bar or dependency cues: the rest is in the panel. -->
<div
  class="bead tone-{bead.tone ?? 'quiet'}"
  class:needs={bead.needs}
  class:done
  class:open
  class:blocked
  class:focus={relation === "focus"}
  class:related={relation === "waits" || relation === "unlocks"}
  class:related-waits={relation === "waits"}
  class:related-unlocks={relation === "unlocks"}
  class:dim={relation === "dim"}
  class:moving={marked && marked.state !== "refused"}
  role="button"
  tabindex="0"
  data-key={cardKey}
  aria-label={ariaLabel}
  onclick={onopen}
  onkeydown={(e) => e.target === e.currentTarget && (e.key === "Enter" || e.key === " ") && (e.preventDefault(), onopen())}
  onmouseenter={() => onhover(true)}
  onmouseleave={() => onhover(false)}
>
  {#if repo}<span class="repo">{repo}</span>{/if}
  <span class="head-row">
    {#if bead.column === "queued" && bead.place}<span class="place">#{bead.place}</span>{/if}
    <span class="title">{bead.title}</span>
  </span>
  {#if meta || signal || (waiting && unlocks.length)}
    <span class="foot">
      {#if meta}<span class="meta">{meta}</span>{/if}
      {#if pr && pullNumber}
        <a class="meta" href={pr} target="_blank" rel="noreferrer" aria-label={`Pull request ${pullNumber}`} onclick={(e) => e.stopPropagation()}>{pullNumber}</a>
      {/if}
      {#if marked}
        <span class="signal mark" class:bad={marked.state === "refused"} role="status">{#if marked.state === "going"}<span class="spin" aria-hidden="true"></span>{/if}{marked.text}</span>
      {:else if bead.signal}<span class="signal">{bead.signal}</span>{/if}
      {#if waiting && unlocks.length}<span class="dep unlocks">Unlocks {unlocks.length}</span>{/if}
    </span>
  {/if}
  {#if stage >= 0}
    <div class="stages" role="img" aria-label={`Stage: ${buildStages[stage].label} (${stage + 1} of ${buildStages.length})`}>
      {#each buildStages as s, i (s.key)}
        <span class="step" class:done={i < stage} class:now={i === stage}>
          <span class="bar"></span>
          <span class="step-label">{s.label}</span>
        </span>
      {/each}
    </div>
  {/if}
  {#if blocked}
    <span class="dep waits" title={waitsOn.map((r) => r.title || r.id).join(", ")}>
      <span class="trunc">{waits.lead}</span>{#if waits.more > 0}<span class="more-deps">+{waits.more}</span>{/if}
    </span>
  {/if}
</div>
