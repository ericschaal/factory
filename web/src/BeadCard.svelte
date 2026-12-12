<script lang="ts">
  import type { Bead } from "./api";
  import { cardMeta, prLabel } from "./card";
  import { dependencyText, relationLabels, stageTracker, waitsOnText, type BeadLookup, type Relation } from "./graph";
  import StageTracker from "./StageTracker.svelte";
  import { mergeSignal, type MergeInfo } from "./mergeline";
  import Icon from "./Icon.svelte";
  import { label, type Mark } from "./pending";

  let {
    bead,
    beads,
    repo,
    showId,
    cardKey,
    open,
    relation = "",
    mark,
    merge,
    onopen,
    onhover,
  }: {
    bead: Bead;
    beads: BeadLookup | undefined;
    repo: string;
    showId: boolean;
    // Finds the card again when the panel it opened closes.
    cardKey: string;
    open: boolean;
    relation?: Relation;
    // The lead's move on it, until the board shows it.
    mark?: Mark;
    merge?: MergeInfo;
    onopen: () => void;
    onhover: (node: HTMLElement) => { destroy: () => void };
  } = $props();

  // Not queued yet: what it unlocks and waits on matters for what comes next.
  const marked = $derived(mark ? label(mark) : null);
  const signal = $derived(marked?.text ?? (bead.atMerge ? mergeSignal(merge) : bead.signal));
  const linePlace = $derived(merge?.row?.place);
  const outside = $derived(merge?.row && !linePlace);
  const waiting = $derived(["needs-you", "shaping", "later", "queued"].includes(bead.column));
  const done = $derived(bead.column === "done");
  const tracker = $derived(bead.column === "building" && !bead.atMerge ? stageTracker(bead) : null);
  const pr = $derived(bead.column === "building" ? bead.pr : undefined);
  const pullNumber = $derived(pr ? prLabel(pr) : undefined);
  const waitsOn = $derived(bead.waitsOn ?? []);
  const unlocks = $derived(bead.unlocks ?? []);
  const waits = $derived(waitsOnText(waitsOn, beads));
  const blocked = $derived(waiting && waitsOn.length > 0);
  const meta = $derived(cardMeta(bead));
  const ariaLabel = $derived(
    [
      bead.column === "queued" && bead.place ? `#${bead.place}` : "",
      bead.title,
      repo,
      showId ? bead.id : "",
      meta.text,
      meta.urgent ? "Urgent" : "",
      relation && relationLabels[relation],
      tracker?.label ?? signal,
      linePlace ? `#${linePlace} in line` : outside ? "Outside the line" : "",
      unlocks.length ? `Unlocks ${unlocks.length}` : "",
      blocked ? `${waits.lead}${waits.more > 0 ? ` +${waits.more}` : ""}` : "",
    ]
      .filter(Boolean)
      .join(", "),
  );
</script>

<div
  class="bead tone-{bead.tone ?? 'quiet'}"
  class:needs={bead.needs}
  class:done
  class:open
  class:moving={marked && marked.state !== "refused"}
  use:onhover
>
  <button
    type="button"
    class="head-row"
    data-key={cardKey}
    aria-label={ariaLabel}
    aria-expanded={open}
    onclick={onopen}
  >
    {#if bead.column === "queued" && bead.place}<span class="place">#{bead.place}</span>{/if}
    <span class="title">{bead.title}</span>
    <Icon name="right" />
  </button>
  <span class="foot">
    {#if repo}<span class="repo"><Icon name="repo" size={14} />{repo}</span>{/if}
    {#if showId}<code>{bead.id}</code>{/if}
    <span class="meta">{meta.text}</span>
    {#if meta.urgent}<span class="meta urgent">Urgent</span>{/if}
    {#if pr && pullNumber}
      <a class="pr" href={pr} target="_blank" rel="noreferrer" aria-label={`Pull request ${pullNumber}`}><Icon name="pr" size={14} />{pullNumber}</a>
    {/if}
    {#if relation}<span class="relation-tag">{relationLabels[relation]}</span>{/if}
    {#if marked}
      <span class="signal mark" class:bad={marked.state === "refused"} role="status">{#if marked.state === "going"}<span class="spin" aria-hidden="true"></span>{/if}{marked.text}</span>
    {:else if !bead.atMerge && (signal || tracker?.round)}
      <span class="signal">
        {#if bead.needs && bead.tone && bead.tone !== "quiet"}<Icon name={bead.tone} size={14} />{/if}
        {signal ?? ""}
        {#if tracker && tracker.round !== null}
          <span class="round-mark" role="img" aria-label={`Round ${tracker.round}`} title={`Round ${tracker.round}`}><Icon name="repeat" size={13} />{tracker.round}</span>
        {/if}
      </span>
    {/if}
    {#if unlocks.length}<span class="dep unlocks" title={unlocks.map((r) => r.title || r.id).join(", ")}>Unlocks {unlocks.length}</span>{/if}
  </span>
  {#if bead.atMerge && !marked}
    <span class="merge-state">
      <Icon name="merge" size={15} />
      {#if linePlace}#{linePlace} in line{:else if outside}Outside the line{:else}Merge{/if}
      <strong class={merge?.stale || merge?.held.length ? "ask" : merge?.row?.tone}>{signal}</strong>
    </span>
  {/if}
  {#if tracker}<StageTracker {tracker} />{/if}
  {#if blocked}
    <span class="dep waits" title={waitsOn.map((r) => dependencyText(r, beads)).join(", ")}>
      <Icon name="link" size={14} />
      <span class="trunc">{waits.lead}</span>{#if waits.more > 0}<span class="more-deps">+{waits.more}</span>{/if}
    </span>
  {/if}
</div>
