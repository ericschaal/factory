<script lang="ts">
  import { cost, duration } from "./usage";
  import type { Bead } from "./api";
  import { cardMeta, prLabel } from "./card";
  import { relationLabels, stageTracker, type BeadLookup, type Relation } from "./graph";
  import { workStatus } from "./dependencies";
  import StageTracker from "./StageTracker.svelte";
  import SourceTag from "./SourceTag.svelte";
  import { mergeSignal, type MergeLineData } from "./mergeline";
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
    merges,
    onopen,
    onrelated,
    ondependencies,
    onmerge,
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
    merges?: MergeLineData;
    onopen: () => void;
    onrelated: (id: string) => void;
    ondependencies: () => void;
    onmerge: () => void;
    onhover: (node: HTMLElement) => { destroy: () => void };
  } = $props();

  const headId = $props.id();
  const marked = $derived(mark ? label(mark) : null);
  const merge = $derived(merges?.byID.get(bead.id));
  const signal = $derived(marked?.text ?? (bead.atMerge ? mergeSignal(merge) : bead.signal));
  const linePlace = $derived(merge?.row?.place);
  const outside = $derived(merge?.row && !linePlace);
  const done = $derived(bead.column === "done");
  const tracker = $derived(bead.column === "building" && !bead.atMerge ? stageTracker(bead) : null);
  const pr = $derived(bead.column === "building" ? bead.pr : undefined);
  const pullNumber = $derived(pr ? prLabel(pr) : undefined);
  const waitsOn = $derived(bead.waitsOn ?? []);
  const unlocks = $derived(bead.unlocks ?? []);
  const blocker = $derived(waitsOn[0]);
  const meta = $derived(cardMeta(bead));
  const ariaLabel = $derived(
    [
      bead.column === "queued" && bead.place ? `#${bead.place}` : "",
      bead.title,
      repo,
      showId ? bead.id : "",
      meta.text,
      bead.source,
      meta.urgent ? "Urgent" : "",
      relation && relationLabels[relation],
      tracker?.label ?? signal,
      linePlace ? `#${linePlace} in line` : outside ? "Outside the line" : "",
      unlocks.length ? `Unlocks ${unlocks.length}` : "",
      blocker ? `Waits on ${waitsOn.length}` : "",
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
    id={headId}
    class="head-row"
    data-key={cardKey}
    aria-label={ariaLabel}
    aria-describedby={bead.source ? headId + "-source" : undefined}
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
    {#if bead.usage}
      <span title="API equivalent and total run time. ≈ includes estimates. + means partial.">{cost(bead.usage)} · {duration(bead.usage.seconds)}</span>
    {/if}
    <SourceTag {bead} control={headId} />
    {#if meta.urgent}<span class="meta urgent">Urgent</span>{/if}
    {#if pr && pullNumber}
      <a class="pr" href={pr} target="_blank" rel="noreferrer" aria-label={`Pull request ${pullNumber}`}><Icon name="pr" size={14} />{pullNumber}</a>
    {/if}
    {#if relation}<span class="relation-tag">{relationLabels[relation]}</span>{/if}
    {#if unlocks.length}
      <button class="dep unlocks" onclick={ondependencies} title={unlocks.map((r) => r.title || r.id).join(", ")}>
        <Icon name="dependencies" size={14} />Unlocks {unlocks.length}<span class="sr"> · View dependencies of {bead.title}</span>
      </button>
    {/if}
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
  </span>
  {#if bead.atMerge && !marked}
    <button class="merge-state" onclick={onmerge}>
      <Icon name="merge" size={15} />
      {#if linePlace}#{linePlace} in line{:else if outside}Outside the line{:else}Merge{/if}
      <strong class={merge?.stale || merge?.held.length ? "ask" : merge?.row?.tone}>{signal}</strong>
      <span class="sr">View merge line for {bead.title}</span>
      <Icon name="right" size={14} />
    </button>
  {/if}
  {#if tracker}<StageTracker {tracker} />{/if}
  {#if blocker}
    {@const state = workStatus(beads?.get(blocker.id), merges?.byID.get(blocker.id))}
    <div class="dep waits">
      <span>Waits on</span>
      <button class="blocker" onclick={() => onrelated(blocker.id)} title={blocker.title || blocker.id}>
        <Icon name="link" size={14} />
        <span class="trunc">{blocker.title || blocker.id}</span>
        <span class="state {state.tone}">{state.text}</span>
      </button>
      {#if waitsOn.length > 1}
        <button class="more-deps" onclick={ondependencies}>
          <span class="short">+{waitsOn.length - 1}</span><span class="all">View all {waitsOn.length}</span>
          <span class="sr"> dependencies of {bead.title}</span>
        </button>
      {/if}
    </div>
  {/if}
</div>
