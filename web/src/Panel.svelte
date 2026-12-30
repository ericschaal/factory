<script lang="ts">
  import { cost, dollars, duration, tokens } from "./usage";
  import Button from "./Button.svelte";
  import Chain from "./Chain.svelte";
  import Choices from "./Choices.svelte";
  import Confirm from "./Confirm.svelte";
  import Icon from "./Icon.svelte";
  import StageTracker from "./StageTracker.svelte";
  import MergeDetails from "./MergeDetails.svelte";
  import type { MergeLineData } from "./mergeline";
  import { answer, approve, bead, comments, drop, later, queue, replan, takeBack, type Bead, type Detail, type Entry, type LeadAnswer, type Question, type Ref, type Result } from "./api";
  import { beadSource, headerFacts, intro, prLabel } from "./card";
  import { chainOf, stageTracker, type BeadLookup } from "./graph";
  import { markdown } from "./markdown";
  import { format, parse } from "./route";
  import { inTextField } from "./search";
  import { dropFailed, escapeKey, plannerForm as showsPlannerForm, queueBesidePlanner, links, provenance, queueCopy, readDeadline, rereads, revision, shown, type Links } from "./panel";
  import { inFlight, label, type Act, type Mark, type Step } from "./pending";
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import { fly } from "svelte/transition";

  let {
    repo,
    id,
    compose = $bindable(),
    mark,
    onBoard,
    boardRead,
    beads,
    merges,
    ondependencies,
    onmerge,
    onopen,
    onclose,
    onsaid,
    onmove,
  }: {
    repo: string;
    id: string;
    compose?: boolean;
    mark: Mark | undefined;
    // The bead as the board last read it, absent when the board does not
    // show it.
    onBoard: Bead | undefined;
    // The version of the board's read of the repo that onBoard comes from.
    boardRead: number;
    beads: BeadLookup | undefined;
    merges?: MergeLineData;
    ondependencies?: () => void;
    onmerge?: () => void;
    onopen: (id: string) => void;
    onclose: () => void;
    // Says what a move did.
    onsaid: (text: string, bad: boolean) => void;
    // Tells the board how a move on this bead goes, for its card.
    onmove: (s: Step) => void;
  } = $props();

  let d = $state<Detail | null>(null);
  let failed = $state("");
  let reading = $state(false);
  // While a move is out the controls wait.
  let pending = $state<Act | "retry" | "parkPlan" | null>(null);
  const cardPending = $derived(pending === null ? inFlight(mark) : null);
  const shownPending = $derived(pending ?? cardPending);
  const busy = $derived(shownPending !== null);
  const cardProgress = $derived(cardPending === "send" ? "Sending answer…" : cardPending ? label({ act: cardPending }).text : "");
  let refused = $state("");

  let dropNeedsRefresh = $state(false);
  let mergedHistory = $state<Entry[] | null>(null);
  let commentsState = $state<"loading" | "loaded" | "failed" | "retrying">("loading");
  const history = $derived(
    (commentsState === "failed" || commentsState === "retrying" ? d?.history : mergedHistory ?? d?.history) ?? []
  );
  const loadingHistory = $derived(commentsState === "retrying" || (mergedHistory === null && commentsState === "loading"));

  // The latest detail read and the board revision it started at, and the
  // latest comments read. A newer read, or closing the panel, aborts them
  // silently; a detail read past its deadline aborts with an error the panel
  // shows.
  let active: AbortController | undefined;
  let activeFor = "";
  let linksRead = $state(0);
  const boardNewer = $derived(boardRead > linksRead);
  let commentsRead: AbortController | undefined;
  let closed = false;
  onDestroy(() => {
    closed = true;
    const reads = [active, commentsRead];
    active = commentsRead = undefined;
    for (const c of reads) c?.abort();
  });

  async function readComments(pending: "loading" | "retrying" = "loading") {
    commentsRead?.abort();
    const mine = new AbortController();
    commentsRead = mine;
    commentsState = pending;
    try {
      const entries = await comments(repo, id, mine.signal);
      if (commentsRead !== mine) return;
      mergedHistory = entries;
      commentsState = "loaded";
    } catch {
      if (commentsRead === mine) commentsState = "failed";
    }
  }

  function retryComments() {
    if (!closed && !reading && commentsState === "failed") void readComments("retrying");
  }

  async function read() {
    if (closed) return;
    active?.abort();
    commentsRead?.abort();
    commentsRead = undefined;
    const mine = new AbortController();
    active = mine;
    const boardNow = untrack(() => onBoard);
    activeFor = revision(boardNow);
    reading = true;
    if (!d) failed = "";
    const deadline = setTimeout(() => mine.abort(new Error(`no answer in ${readDeadline / 1000}s`)), readDeadline);
    try {
      const x = await bead(repo, id, mine.signal);
      if (active !== mine) return;
      // The bead changed under the lead's picks: they were for what it was.
      if (d && (x.hash !== d.hash || x.question?.id !== d.question?.id)) reset();
      d = x;
      linksRead = x.read ?? 0;
      dropNeedsRefresh = false;
      failed = "";
      // Wait for details before issuing another bd read against embedded Dolt.
      void readComments();
    } catch (e) {
      if (active === mine) {
        failed = String(mine.signal.aborted ? mine.signal.reason : e);
        if (commentsState === "loading" || commentsState === "retrying") commentsState = "failed";
      }
    } finally {
      clearTimeout(deadline);
      if (active === mine) reading = false;
    }
  }

  const view = $derived(shown(d, onBoard));
  const tracker = $derived(view.bead?.column === "building" && !view.bead.atMerge ? stageTracker(view.bead) : null);

  async function copyId() {
    try {
      await navigator.clipboard.writeText(id);
      onsaid(`Copied ${id}`, false);
    } catch {
      onsaid("Couldn’t copy the ID. Select the ID at the top of the panel to copy it manually.", true);
    }
  }

  $effect(() => {
    if (rereads(untrack(() => d), onBoard, untrack(() => reading || !!failed) ? activeFor : null)) untrack(read);
  });

  let previousCardMove: Act | null = null;
  $effect(() => {
    const answered = previousCardMove !== null && cardPending === null && (!mark || !("refused" in mark));
    const clearedDrop = previousCardMove === "drop" && !mark;
    previousCardMove = cardPending;
    if (clearedDrop) dropNeedsRefresh = true;
    if (answered && !clearedDrop) {
      refused = "";
      untrack(reset);
    }
    if (answered) untrack(read);
  });

  // The escalation's answer: an option's letter, or "own" for words.
  let chosen = $state("");
  let words = $state("");
  // The planner's questions: each one's option, or "own" for words, and a note.
  let picks = $state<Record<number, string>>({});
  let owns = $state<Record<number, string>>({});
  let note = $state("");
  let noting = $state(false);
  let again = $state(false);
  let confirming = $state<"drop" | "deny" | null>(null);
  let confirm: ReturnType<typeof Confirm> | undefined;
  let dropButton = $state<HTMLButtonElement>();
  let denyButton = $state<HTMLButtonElement>();
  let panel = $state<HTMLElement>();

  // “Something else” on a card is a one-time request, not a default for later reads.
  $effect(() => {
    if (!compose || !d) return;
    compose = false;
    if (d.waiting && d.question) chosen = "own";
    else if (showsPlannerForm(d) && d.planning?.length === 1) picks[0] = "own";
    else return;
    void tick().then(() => panel?.querySelector("textarea")?.focus());
  });

  function askToDrop(what: "drop" | "deny") {
    refused = "";
    confirming = what;
  }

  function reset() {
    chosen = words = note = "";
    picks = {};
    owns = {};
    noting = again = false;
    confirming = null;
  }

  // The controls wait for the move only: the bead is read again, and the
  // board shows the move, in the background.
  async function act(what: Act | "retry" | "parkPlan", move: () => Promise<Result>) {
    if (busy || (what === "drop" && dropNeedsRefresh)) return;
    pending = what;
    refused = "";
    onmove({ act: what === "retry" ? "send" : what === "parkPlan" ? "later" : what });
    let res: Result;
    try {
      res = await move();
    } catch (e) {
      refused = String(e);
      onsaid(refused, true);
      onmove({ failed: refused });
      pending = null;
      return;
    }
    onmove({ answer: res });
    if (res.error) {
      refused = res.error;
      onsaid(refused, true);
      if (res.stale) read();
    } else {
      onsaid(res.message ?? "", false);
      reset();
      read();
    }
    pending = null;
  }

  const pickOf = (i: number, q: Question) => picks[i] ?? q.pick;

  // What sending the picks does: an option that closes wins over one that
  // sets it for later (then: park), and either over planning (pipeline.PlanSend).
  function outcome(qs: Question[]): "close" | "later" | "" {
    const thens = qs.map((q, i) => q.options.find((o) => o.letter === pickOf(i, q))?.then);
    return thens.includes("close") ? "close" : thens.includes("park") ? "later" : "";
  }
  const sendLabel = { close: "Close it", later: "Not now", "": "Send to planner" };
  // On the last round only an answer that sets it for later or closes it goes through.
  const spent = $derived(!!d?.lastRound && outcome(d.planning ?? []) === "");
  const changed = $derived(Object.keys(picks).length > 0);

  function leadAnswers(qs: Question[]): LeadAnswer[] {
    return qs.map((q, i) => {
      const p = pickOf(i, q);
      if (p === "own") return { choice: "", text: (owns[i] ?? "").trim() };
      return { choice: p === q.pick ? "ok" : p, text: "" };
    });
  }

  function sendAnswer() {
    if (!d) return;
    const q = d.question;
    const c = chosen || q?.pick || "own";
    const [letter, text] = c === "own" ? ["", words.trim()] : [c, ""];
    act("send", () => answer(repo, id, q?.id ?? "", letter, text));
  }

  const canAnswer = $derived((chosen || d?.question?.pick || "own") !== "own" || !!words.trim());
  const ownMissing = $derived(
    (d?.planning ?? []).some((q, i) => pickOf(i, q) === "own" && !(owns[i] ?? "").trim()),
  );

  // The description without the planner's questions, which the panel asks
  // itself.
  const summary = $derived((d?.description ?? "").split(/\n*## Open questions\b/)[0].trim());
  const opening = $derived(intro(summary));

  let now = $state(Date.now());
  $effect(() => {
    const t = setInterval(() => (now = Date.now()), 30_000);
    return () => clearInterval(t);
  });
  const minutes = (t: string) => Math.max(1, Math.round((now - new Date(t).getTime()) / 60_000));
  const when = (t: string) => new Date(t).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
  const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;

  // The panel is keyed by its bead, so it mounts again for each one opened.
  let closer = $state<HTMLButtonElement>();
  let detailRetry = $state<HTMLButtonElement>();
  const cardProgressId = $props.id();

  function confirmationReturn(what: "drop" | "deny") {
    const opener = what === "deny" ? denyButton : dropButton;
    if (opener && !opener.disabled) return opener;
    if (detailRetry && !detailRetry.disabled) return detailRetry;
    return closer;
  }

  onMount(() => closer?.focus());

  function keydown(e: KeyboardEvent) {
    if (e.key !== "Escape") return;
    if (confirming) {
      if (!e.repeat) void confirm?.cancel();
      return;
    }
    const what = escapeKey(inTextField(e.target), busy, e.repeat);
    if (what === "blur") (e.target as HTMLElement).blur();
    else if (what === "close") onclose();
  }

  function slideIn(node: Element) {
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    return fly(node, { x: "100%", opacity: 1, duration: reduced ? 0 : 150 });
  }
</script>

<svelte:window onkeydown={keydown} />

{#snippet dropConfirm(what: "drop" | "deny", bead: Detail)}
  <Confirm
    bind:this={confirm}
    message={`This drops “${bead.title}” and stops all work on it.`}
    label={what === "deny" ? "Deny" : "Drop bead"}
    loading={shownPending === what}
    disabled={busy}
    confirmDisabled={what === "drop" && dropNeedsRefresh}
    error={refused}
    onconfirm={() => act(what, () => drop(repo, bead))}
    oncancel={() => { confirming = null; refused = ""; }}
    opener={() => confirmationReturn(what)}
  />
{/snippet}

{#snippet refs(label: string, list: Ref[])}
  <div class="refs">
    <span class="label">{label}</span>
    {#each list as r (r.id)}
      <button class="chip" onclick={() => onopen(r.id)} title={r.id}>{r.title || r.id}</button>
    {/each}
  </div>
{/snippet}

{#snippet sourceLine(b: Parameters<typeof beadSource>[0])}
  {@const source = beadSource(b)}
  {#if source}
    <p class="meta">{#each source.parts as part}
      {#if part.bead}
        {@const origin = part.bead}
        <a href={format({ ...parse(location.hash), bead: { repo, id: origin } })} title={part.title} onclick={(e) => {
          if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
          e.preventDefault();
          onopen(origin);
        }}>{part.text}</a>
      {:else if part.href}
        <a href={part.href} target="_blank" rel="noreferrer">{part.text}</a>
      {:else}{part.text}{/if}
    {/each}</p>
  {/if}
{/snippet}

{#snippet dependencies(b: Links)}
  {@const chain = chainOf(b, beads)}
  {#if chain}
    <Chain {chain} waitsOn={b.waitsOn ?? []} {beads} {merges} {onopen} onshow={ondependencies} />
  {/if}
{/snippet}

{#snippet covered(b: Pick<Bead, "covered">)}
  {#if b.covered?.length}
    <p class="lede">Its goal already asks for these, so they need no yes:</p>
    <ul class="risks">
      {#each b.covered as c (c.risk)}<li>it {c.risk}: goal <code>{c.goal}</code> says “{c.quote}”</li>{/each}
    </ul>
  {/if}
{/snippet}

{#snippet queueAct(d: Detail, alert = true)}
  {@const copy = queueCopy(d)}
  <section class="act" class:tone-act={d.needs}>
    <h3>{copy.heading}</h3>
    <p class="lede">{copy.lede}</p>
    {#if d.risks?.length && !d.shapeFirst}
      <p class="lede">Queueing it allows it to:</p>
      <ul class="risks">
        {#each d.risks as r (r)}<li>{r}</li>{/each}
      </ul>
    {/if}
    {@render covered(d)}
    {#if alert && refused}<p class="bad" role="alert">{refused}</p>{/if}
    <div class="actions">
      <Button variant={d.needs ? "primary" : "secondary"} loading={shownPending === "queue"} disabled={busy} onclick={() => act("queue", () => queue(repo, id, d.hash ?? ""))}>Queue it</Button>
    </div>
  </section>
{/snippet}

{#snippet plannerForm(qs: Question[], primary: boolean)}
  {@const decision = outcome(qs)}
  {@const action = decision === "later" ? "parkPlan" : "send"}
  {#each qs as q, i (i)}
    <Choices options={q.options} pick={q.pick} bind:value={() => pickOf(i, q), (v) => (picks = { ...picks, [i]: v ?? q.pick })} bind:text={() => owns[i] ?? "", (v) => (owns[i] = v)} name="q{i}" own="text" legend={q.ask} disabled={busy} />
  {/each}
  {#if spent}
    <p class="lede">The planner has asked twice already. Pick an answer that says not now or closes it, drop it, or work it out with the planner in your terminal.</p>
  {:else if noting}
    <textarea rows="3" name="note" aria-label="Note for the planner" bind:value={note} disabled={busy} placeholder="Add a note for the planner…"></textarea>
  {/if}
  <div class="actions">
    <Button variant={primary ? "primary" : "secondary"} loading={pending === action} disabled={busy || ownMissing || spent} onclick={() => d && act(action, () => replan(repo, d!, leadAnswers(qs), note))}>{sendLabel[decision]}</Button>
    {#if !noting && !d?.lastRound}<Button variant="quiet" disabled={busy} onclick={() => (noting = true)}>Add a note</Button>{/if}
    {#if changed}<Button variant="quiet" disabled={busy} onclick={() => (picks = {})}>Use the recommendations</Button>{/if}
  </div>
{/snippet}

<p id={cardProgressId} class="sr" role="status">{cardProgress}</p>
<aside class="panel" bind:this={panel} in:slideIn|global aria-label={view.bead?.title ?? id} aria-busy={busy || (reading && !d)}>
  <div class="top">
    <Icon name="repo" />
    <span class="repo trunc" title={repo}>{repo}</span>
    <span aria-hidden="true">/</span>
    <code class="trunc" title={id}>{id}</code>
    <Button variant="quiet" onclick={copyId} aria-label="Copy bead ID" title="Copy bead ID"><Icon name="copy" /></Button>
    <Button variant="quiet" class="close" bind:element={closer} onclick={onclose} aria-label="Close" title="Close (Esc)" aria-describedby={cardProgress ? cardProgressId : undefined}><Icon name="close" size={20} /></Button>
  </div>

  {#if cardPending}
    <p class="status card-progress" aria-hidden="true"><span class="spin"></span>
      {cardProgress}
    </p>
  {/if}

  {#if view.bead}
    <hgroup>
      <h2 class="name">{view.bead.title}</h2>
      <p class="meta">
        {headerFacts(view.bead)}
        {#if Date.parse(view.bead.updated) > 0}
          <span class="changed">Card updated <time datetime={view.bead.updated}>{when(view.bead.updated)}</time></span>
        {/if}
      </p>
      {@render sourceLine(d ? provenance(d, onBoard, boardNewer) : view.bead)}
    </hgroup>
    {#if tracker}<StageTracker {tracker} />{/if}
    {#if view.bead.atMerge}
      <MergeDetails {id} data={merges} {onopen} onshow={onmerge} />
    {:else if view.bead.column === "queued" && onBoard?.column === "queued" && onBoard.place && !view.bead.waitsOn?.length}
      <p class="status">#{onBoard.place} in the queue for {repo}</p>
    {/if}
  {/if}

  {#if !view.acts && view.bead}
    {@const b = view.bead}
    {#if b.signal && !b.atMerge}<p class="status">{b.signal}</p>{/if}
    {#if b.risks?.length}
      <p class="lede">It asks to:</p>
      <ul class="risks">
        {#each b.risks as r (r)}<li>{r}</li>{/each}
      </ul>
    {/if}
    {@render covered(b)}
    {#if b.parent}{@render refs("Epic", [{ id: b.parent, title: b.epic ?? "" }])}{/if}
    {@render dependencies(b)}
  {/if}
  {#if failed}
    <div class="read-error bad">
      <span role="alert">Could not read {id}: {failed}</span>
      <button class="is-secondary" type="button" bind:this={detailRetry} disabled={busy || reading} onclick={read}>Retry</button>
    </div>
  {/if}

  {#if !d}
    {#if !failed}
      {#if !view.bead}<div class="skeleton line wide" aria-hidden="true"></div>{/if}
      <div class="skeleton block" aria-hidden="true"></div>
      {#each { length: 2 } as _}
        <div class="fold" aria-hidden="true"><div class="skeleton line"></div></div>
      {/each}
      <p class="sr" role="status">Loading {id}…</p>
    {/if}
  {:else}
    {#if opening.get || opening.watch}
      <dl class="intro">
        {#if opening.get}<dt>You get</dt><dd>{@html markdown(opening.get, true)}</dd>{/if}
        {#if opening.watch}<dt>Watch out</dt><dd>{@html markdown(opening.watch, true)}</dd>{/if}
      </dl>
    {:else if opening.lead}
      <p class="summary">{@html markdown(opening.lead, true)}</p>
    {/if}

    {#if d.dropping}
      <p class="status">{dropFailed(d, onBoard) ? "The drop failed; the factory tries it again each tick" : "Being dropped"}</p>
    {:else if d.waiting}
      <section class="act tone-alarm">
        {#if d.question}
          {@const q = d.question}
          <h3><span>{@html markdown(q.ask, true)}</span></h3>
          <p class="lede">{@html markdown(q.proposal, true)}</p>
          <Choices options={q.options} pick={q.pick} bind:value={chosen} bind:text={words} name="answer" own="text" disabled={busy} />
          <p class="why">Recommended because {@html markdown(q.why, true)}</p>
        {:else}
          <h3>It waits for your answer</h3>
          <textarea rows="3" name="answer" aria-label="Your answer" bind:value={words} disabled={busy} placeholder="Say what to do…"></textarea>
        {/if}
        {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
        <div class="actions"><Button loading={shownPending === "send"} disabled={busy || !canAnswer} onclick={sendAnswer}><Icon name="send" />Send answer</Button></div>
      </section>
    {:else if d.replanning}
      <section class="act">
        {#if d.plannerSince}
          <h3><span class="spin" aria-hidden="true"></span>The planner is on it · {minutes(d.plannerSince)} min</h3>
        {:else}
          <h3>Waiting for the planner</h3>
          <p class="lede">It starts when the dispatcher has a free run slot.</p>
        {/if}
        {#if d.answers}
          <details>
            <summary>What you sent</summary>
            <div class="md">{@html markdown(d.answers.replace(/^The lead's answers for the planner:\s*/, ""))}</div>
          </details>
        {/if}
        {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
        <div class="actions">
          <Button variant="secondary" loading={shownPending === "takeBack"} disabled={busy} onclick={() => act("takeBack", () => takeBack(repo, id))}>
            Take it back
          </Button>
        </div>
      </section>
    {:else if showsPlannerForm(d)}
      {@const qs = d.planning ?? []}
      {#if d.replanFailed}
        <section class="act tone-alarm">
          <h3>Replanning failed</h3>
          <p class="lede">{d.replanFailed}</p>
          {#if refused && !again}<p class="bad" role="alert">{refused}</p>{/if}
          <div class="actions">
            <Button loading={shownPending === "retry"} disabled={busy} onclick={() => d && act("retry", () => replan(repo, d!, [], ""))}>Try again</Button>
            {#if !again}<Button variant="quiet" disabled={busy} onclick={() => (again = true)}>Answer again</Button>{/if}
          </div>
          {#if again}
            <hr />
            {@render plannerForm(qs, false)}
            {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
          {/if}
        </section>
      {:else}
        <section class="act" class:tone-ask={qs.length > 0}>
          {#if qs.length}
            <h3>The planner needs {plural(qs.length, "answer", "answers")}</h3>
          {:else}
            <h3>Being shaped</h3>
            <p class="lede">Refinement sends it to the planner, or you can now.</p>
          {/if}
          {@render plannerForm(qs, true)}
          {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
        </section>
      {/if}
      {#if queueBesidePlanner(d)}{@render queueAct(d, false)}{/if}
    {:else if d.column === "needs-you" && d.meetsBar && d.toApprove?.length}
      <section class="act tone-act">
        <h3>Approve its risks</h3>
        {#if confirming === "deny"}
          {@render dropConfirm("deny", d)}
        {:else}
          <ul class="risks">
            {#each d.toApprove as r (r)}<li>{r}</li>{/each}
          </ul>
          {@render covered(d)}
          <p class="lede">It then joins the queue on its turn. Deny drops it.</p>
          {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
          <div class="actions">
            <Button loading={shownPending === "approve"} disabled={busy} onclick={() => d && act("approve", () => approve(repo, id, d!.hash ?? ""))}><Icon name="check" />Approve</Button>
            <Button variant="quiet" bind:element={denyButton} loading={shownPending === "deny"} disabled={busy || confirming !== null} onclick={() => askToDrop("deny")}>Deny</Button>
          </div>
        {/if}
      </section>
    {:else if d.canQueue}
      {@render queueAct(d)}
    {:else if d.ready && d.notWhy && d.column === "needs-you"}
      <section class="act tone-alarm">
        <h3>The spec falls short</h3>
        <p class="lede">{d.notWhy.replace(/^it no longer meets the bar: /, "")}.</p>
        {@render plannerForm([], true)}
        {#if refused}<p class="bad" role="alert">{refused}</p>{/if}
      </section>
    {:else if d.ready && d.notWhy}
      <p class="status">Ready, but it can't be queued: {d.notWhy}</p>
    {:else if d.signal && !d.atMerge}
      <p class="status">{d.signal}</p>
    {/if}

    {#if d.pr}
      {@const number = prLabel(d.pr)}
      <a class="pr" href={d.pr} title={d.pr} target="_blank" rel="noreferrer">
        <Icon name="pr" />{number ? `Pull request ${number}` : d.pr}
      </a>
    {/if}
    {#if d.parent}{@render refs("Epic", [d.parent])}{/if}
    {@render dependencies(links(d, onBoard, boardNewer))}
    {#if d.children?.length}{@render refs("Beads", d.children)}{/if}

    {#if summary || d.acceptance || d.design}
      <details class="fold">
        <summary>Spec<Icon name="down" /></summary>
        {#if summary}<h4>Description</h4><div class="md">{@html markdown(summary)}</div>{/if}
        {#if d.acceptance}<h4>Acceptance</h4><div class="md">{@html markdown(d.acceptance)}</div>{/if}
        {#if d.design}<h4>Design</h4><div class="md">{@html markdown(d.design)}</div>{/if}
      </details>
    {/if}
    {#if d.usage && d.runs?.length}
      <details class="fold">
        <summary>Usage <span class="count">{cost(d.usage)} · {duration(d.usage.seconds)}</span><Icon name="down" /></summary>
        <p>{tokens(d.usage).toLocaleString()} recorded tokens · {plural(d.usage.runs, "run", "runs")} · {d.usage.unknown} incomplete</p>
        <p>API equivalent includes estimates (≈). A + marks partial totals.</p>
        <ol class="history">
          {#each d.runs as run}
            <li>
              <strong>{run.stage} · {cost(run.total)} · {duration(run.total.seconds)}</strong>
              <div>{new Date(run.time).toLocaleString()} · {run.outcome}</div>
              {#each run.models as m}
                <div>{m.model}{m.inferred ? " (inferred)" : ""} ·
                  {#if m.cost_usd && !m.unpriced}{dollars(m.cost_usd)}
                  {:else if m.estimated_usd != null}≈{dollars(m.estimated_usd)}
                  {:else if m.cost_usd}{dollars(m.cost_usd)}+
                  {:else}Unpriced{/if}
                </div>
                {#if tokens(m)}
                  <div>{m.input ?? 0} in · {m.output ?? 0} out · {m.cache_read ?? 0} read · {m.cache_write ?? 0} written</div>
                {:else}
                  <div>Token counts unavailable</div>
                {/if}
              {/each}
            </li>
          {/each}
        </ol>
      </details>
    {/if}
    {#if history.length || loadingHistory || commentsState === "failed"}
      <details class="fold">
        <summary>History <span class="count">{history.length}</span><Icon name="down" /></summary>
        {#if loadingHistory}
          <p>Loading comments…</p>
        {:else if commentsState === "failed"}
          <p class="bad">Could not load comments.</p>
          <Button variant="secondary" disabled={reading} onclick={retryComments}>Retry comments</Button>
        {/if}
        <ol class="history">
          {#each history as e, i (i)}
            <li>
              <span class="what">{e.what === "comment" ? e.who || "Comment" : e.what}</span>
              <span class="time">{when(e.time)}</span>
              {#if e.detail}<div class="md">{@html markdown(e.detail)}</div>{/if}
              {#if e.link}<a href={e.link} target="_blank" rel="noreferrer">{e.link}</a>{/if}
            </li>
          {/each}
        </ol>
      </details>
    {/if}

    {#if d.column !== "done" && !d.dropping}
      <div class="danger">
        {#if d.canLater && !confirming}
          <Button variant="quiet" loading={shownPending === "later"} disabled={busy} onclick={() => d && act("later", () => later(repo, id, d!.hash ?? ""))}>Not now</Button>
        {/if}
        {#if confirming === "drop"}
          {@render dropConfirm("drop", d)}
        {:else if !confirming}
          <Button variant="quiet" class="drop" bind:element={dropButton} disabled={busy || dropNeedsRefresh} onclick={() => askToDrop("drop")}><Icon name="trash" />Drop this bead</Button>
        {/if}
      </div>
    {/if}
  {/if}
</aside>

<style>
  .panel:has(:global(button.loading)) .card-progress { display: none; }
</style>
