<script lang="ts">
  import Button from "./Button.svelte";
  import Confirm from "./Confirm.svelte";
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import { answerGoal, board, dropMany, key, type Bead, type Goal, type Result, type View } from "./api";
  import {
    columnLabels,
    compareBeads,
    compareBuilding,
    compareQueued,
    dependencyText,
    groupShaping,
    nextToLand,
    orderLater,
    relationLabels,
    relationOf,
    selectedGoals,
    stripCounts,
    waitGroupRelation,
  } from "./graph";
  import { answeredMany, dismiss, markKey, shown as shownMarks, step, type Act, type Marks, type Step } from "./pending";
  import BeadCard from "./BeadCard.svelte";
  import MergeLine from "./MergeLine.svelte";
  import { linePlaces, showLine } from "./mergeline";
  import CardAct from "./CardAct.svelte";
  import Panel from "./Panel.svelte";
  import { fly } from "svelte/transition";
  import { toastTimeout } from "./toast";
  import { boardTitle, connectionLabel, outdated } from "./board-status";
  import { announcedVersion, onAnnounce, readTimeout } from "./reads";
  import { inTextField, matches } from "./search";

  import { format, parse, type Stage } from "./route";
  type Item = { repo: string; bead: Bead };

  const flowCols: { col: Exclude<Stage, "later">; sub?: string }[] = [
    { col: "shaping" },
    { col: "queued" },
    { col: "building" },
    { col: "done", sub: "last 7 days" },
  ];

  const initialRoute = parse(location.hash);
  let view = $state<View | null>(null);
  const readVersions = $derived(new Map(view?.repos.map((r) => [r.name, r.read])));
  const repoBeads = $derived(new Map(view?.repos.map((r) =>
    [r.name, new Map(r.beads.map((b) => [b.id, b]))],
  )));
  let failed = $state("");
  let reading = $state(false);
  let live = $state(false);
  let connected = $state(false);
  let requestedRepo = $state(initialRoute.repo);
  const repo = $derived(view?.repos.find((r) => r.name === requestedRepo)?.name ?? "all");
  let note = $state<{ text: string; bad: boolean } | null>(null);
  let noteTimer: ReturnType<typeof setTimeout> | undefined;
  let destroyed = false;
  let opened = $state<{ repo: string; id: string } | null>(initialRoute.bead ?? null);
  let hovered = $state.raw<{ repo: string; id: string } | null>(null);
  let picked = $state<Stage | null>(initialRoute.stage ?? null);
  let expanded = $state<string[]>([]);
  let search = $state("");
  let searchEl = $state<HTMLInputElement>();
  const searching = $derived(search.trim() !== "");
  // Set when `/` closes the panel that covers the search box, so the box
  // takes focus once the panel has gone.
  let searchAfterClose = false;

  // A new search shows other beads, so an open bulk-drop confirmation closes.
  function setSearch(text: string) {
    search = text;
    droppingStale = false;
  }

  function covered(el: HTMLElement): boolean {
    const r = el.getBoundingClientRect();
    const at = document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2);
    return !at || !el.contains(at);
  }

  function windowKey(e: KeyboardEvent) {
    if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey || inTextField(e.target) || !searchEl) return;
    e.preventDefault();
    if (opened && covered(searchEl)) {
      searchAfterClose = true;
      close();
    } else searchEl.focus();
  }

  function searchKey(e: KeyboardEvent) {
    if (e.key !== "Escape") return;
    e.stopPropagation();
    setSearch("");
    boardEl?.focus();
  }
  // The lead's moves on the board, by markKey, until the board shows them.
  let marks = $state<Marks>({});

  // Where focus goes back to when the panel closes: what opened it from the
  // board, or that bead's card when it was drawn again since, or the board.
  let opener: { el: Element | null; key: string } | null = null;
  let boardEl = $state<HTMLElement>();
  let closing = false;

  function writeRoute(push = false) {
    const hash = format({
      key,
      bead: opened ?? undefined,
      stage: picked ?? undefined,
      repo: view ? repo : requestedRepo,
    });
    if (push) history.pushState({ boardPanel: true }, "", hash);
    else history.replaceState(history.state, "", hash);
  }

  function open(r: string, id: string) {
    const push = !opened;
    if (push) opener = { el: document.activeElement, key: markKey(r, id) };
    opened = { repo: r, id };
    writeRoute(push);
  }

  function close() {
    if (closing) return;
    if (history.state?.boardPanel) {
      closing = true;
      history.back();
    } else {
      const previous = opened;
      opened = null;
      writeRoute();
      if (previous) restoreFocus(previous);
    }
  }

  function readRoute() {
    closing = false;
    const route = parse(location.hash);
    const previous = opened;
    opened = route.bead ?? null;
    droppingStale = false;
    if (previous && !opened) {
      writeRoute();
      restoreFocus(previous);
    } else {
      picked = route.stage ?? null;
      requestedRepo = route.repo;
    }
  }

  async function restoreFocus(previous: NonNullable<typeof opened>) {
    const back = opener ?? { el: null, key: markKey(previous.repo, previous.id) };
    opener = null;
    await tick();
    if (searchAfterClose && searchEl) {
      searchAfterClose = false;
      searchEl.focus();
      return;
    }
    const el = back?.el;
    const card = back && document.querySelector(`[data-key="${CSS.escape(back.key)}"]`);
    const to = el instanceof HTMLElement && el !== document.body && el.isConnected ? el : card instanceof HTMLElement ? card : boardEl;
    to?.focus();
  }

  function moved(r: string, id: string, s: Step) {
    marks = step(marks, markKey(r, id), s, readVersions);
  }

  // A move from a card: the card is marked at once, and shows the refusal
  // if the factory refuses it.
  async function act(r: string, id: string, what: Act, call: () => Promise<Result>) {
    moved(r, id, { act: what });
    let res: Result;
    try {
      res = await call();
    } catch (e) {
      moved(r, id, { failed: String(e) });
      say(String(e), true);
      return String(e);
    }
    moved(r, id, { answer: res });
    say(res.message ?? res.error ?? "", !!res.error);
    return res.error ?? "";
  }

  // A refusal stays on its card until the lead turns from the bead.
  let left: string | null = null;
  $effect(() => {
    const k = opened ? markKey(opened.repo, opened.id) : null;
    if (left && left !== k) {
      const gone = left;
      untrack(() => (marks = dismiss(marks, gone)));
    }
    left = k;
  });

  // A board older than the one shown is dropped: it would put the board
  // back as it was. Of the reads that fail, only the latest says so.
  let reads = 0;
  // The highest version announced while a read was in flight, read once
  // that read returns if the board it brought is older.
  let awaited: number | undefined;
  async function load() {
    const n = ++reads;
    reading = true;
    if (!view) failed = "";
    try {
      const v = await board(AbortSignal.timeout(readTimeout));
      if (view && outdated(v, view)) return;
      view = v;
      marks = shownMarks(marks, readVersions);
      if (n === reads) failed = "";
    } catch (e) {
      if (n === reads) failed = String(e);
    } finally {
      if (n === reads) {
        reading = false;
        const a = awaited;
        awaited = undefined;
        if (a !== undefined && onAnnounce(a, view ?? undefined, false) === "read") load();
      }
    }
  }

  function announced(e: MessageEvent) {
    const v = announcedVersion(e.lastEventId);
    switch (onAnnounce(v, view ?? undefined, reading)) {
      case "read":
        load();
        break;
      case "after":
        awaited = Math.max(awaited ?? 0, v!);
        break;
    }
  }

  onMount(() => {
    if (!key) return;
    load();
    // The server says changed once a new board is ready to read.
    const es = new EventSource("/api/events");
    es.onopen = () => {
      live = true;
      connected = true;
    };
    es.onerror = () => (live = false);
    es.onmessage = announced;
    window.addEventListener("popstate", readRoute);
    return () => {
      es.close();
      window.removeEventListener("popstate", readRoute);
    };
  });

  const shown = $derived(view ? view.repos.filter((r) => repo === "all" || r.name === repo) : []);
  const loadingRepos = $derived(shown.filter((r) => r.read === 0 && !r.error));
  const found = $derived(
    searching
      ? shown.map((r) => ({
          ...r,
          beads: r.beads.filter((b) => matches(b, search)),
          goals: r.goals.filter((g) => matches({ id: g.id, title: g.goal }, search)),
        }))
      : shown,
  );
  const many = $derived((view?.repos.length ?? 0) > 1);
  const showRepo = $derived(shown.length > 1);
  const goals = $derived(view ? selectedGoals(view.repos, repo) : []);
  const counts = $derived(stripCounts(found.flatMap((r) => r.beads)));

  function itemsOf(col: string): Item[] {
    return found.flatMap((r) => r.beads.filter((b) => b.column === col).map((b) => ({ repo: r.name, bead: b })));
  }

  const needsYou = $derived(itemsOf("needs-you").sort((a, b) => compareBeads(a.bead, b.bead)));
  const idleGoalsOf = (repos: typeof shown) =>
    repos.flatMap((r) => r.goals.filter((g) => r.idle?.includes(g.id)).map((goal) => ({ repo: r.name, goal })));
  const idleGoals = $derived(idleGoalsOf(found));
  const needsYouCount = $derived(needsYou.length + idleGoals.length);
  // The tab counts everything that needs the lead, whatever the search hides.
  const allNeedsYouCount = $derived(
    shown.reduce((n, r) => n + r.beads.filter((b) => b.column === "needs-you").length, 0) + idleGoalsOf(shown).length,
  );
  $effect(() => {
    document.title = boardTitle(allNeedsYouCount);
  });
  // The goals answered from the board, by repo and id, until the board drops them.
  let answeringGoal = $state<Record<string, boolean>>({});

  async function goalAnswer(r: string, g: Goal, done: boolean) {
    const k = r + "/" + g.id;
    answeringGoal[k] = done;
    let res: Result;
    try {
      res = await answerGoal(r, g.id, done);
    } catch (e) {
      res = { error: String(e) };
    }
    delete answeringGoal[k];
    say(res.message ?? res.error ?? "", !!res.error);
    if (!res.error) load();
  }
  const building = $derived(itemsOf("building").sort((a, b) => compareBuilding(a.bead, b.bead)));
  const queued = $derived(itemsOf("queued").sort((a, b) => compareQueued(a.bead, b.bead)));
  const shaping = $derived(itemsOf("shaping"));
  const later = $derived(itemsOf("later").sort((a, b) => compareBeads(a.bead, b.bead)));
  const done = $derived(itemsOf("done").sort((a, b) => b.bead.updated.localeCompare(a.bead.updated)));
  const next = $derived(nextToLand(building, queued));
  // Each repo's merge line, shown while it has beads at the merge stage, and
  // each bead's place in it by markKey.
  const lines = $derived(found.flatMap((r) => (showLine(r.line, r.beads) ? [{ repo: r.name, line: r.line }] : [])));
  const places = $derived(
    new Map(lines.flatMap(({ repo: r, line }) => [...linePlaces(line)].map(([id, n]) => [markKey(r, id), n] as const))),
  );

  const active = $derived.by(() => {
    const ref = opened ?? hovered;
    if (!ref) return null;
    const r = shown.find((x) => x.name === ref.repo);
    const b = r?.beads.find((x) => x.id === ref.id);
    return b ? { repo: ref.repo, bead: b } : null;
  });

  function trackHover(node: HTMLElement, ref: { repo: string; id: string }) {
    let timer: ReturnType<typeof setTimeout> | undefined;
    function enter() {
      timer = setTimeout(() => (hovered = ref), 150);
    }
    function leave() {
      clearTimeout(timer);
      if (hovered === ref) hovered = null;
    }
    node.addEventListener("mouseenter", enter);
    node.addEventListener("mouseleave", leave);
    return {
      destroy() {
        leave();
        node.removeEventListener("mouseenter", enter);
        node.removeEventListener("mouseleave", leave);
      },
    };
  }

  function pick(col: Stage) {
    setStage(picked === col ? null : col);
  }

  function setStage(stage: Stage | null) {
    picked = stage;
    droppingStale = false;
    writeRoute();
  }

  function setRepo(name: string) {
    requestedRepo = name === "all" ? undefined : name;
    droppingStale = false;
    writeRoute();
  }

  function toggleWait(key: string) {
    expanded = expanded.includes(key) ? expanded.filter((k) => k !== key) : [...expanded, key];
  }

  let droppingStale = $state(false);
  let busyStale = $state(false);
  let staleError = $state("");
  let staleButton = $state<HTMLButtonElement>();
  async function dropStale(stale: Item[]) {
    busyStale = true;
    staleError = "";
    for (const it of stale) moved(it.repo, it.bead.id, { act: "drop" });
    let res: Result;
    try {
      res = await dropMany(stale.map((it) => ({ repo: it.repo, id: it.bead.id, seen: it.bead.seen ?? "" })));
    } catch (e) {
      res = { error: String(e) };
    }
    const refs = stale.map((it) => ({ repo: it.repo, id: it.bead.id }));
    marks = answeredMany(marks, refs, res, many, readVersions);
    staleError = res.error ?? (res.failed?.length || res.skipped?.length ? res.message ?? "" : "");
    busyStale = false;
    if (!staleError) droppingStale = false;
    say(res.message ?? res.error ?? "", !!res.error || !!res.failed?.length);
  }

  function dismissNote() {
    clearTimeout(noteTimer);
    noteTimer = undefined;
    note = null;
  }

  function say(text: string, bad = false) {
    if (destroyed || !text) return;
    clearTimeout(noteTimer);
    note = { text, bad };
    const timeout = toastTimeout(bad);
    noteTimer = timeout === null ? undefined : setTimeout(dismissNote, timeout);
  }

  onDestroy(() => {
    destroyed = true;
    clearTimeout(noteTimer);
  });

  function toastTransition(node: Element) {
    const reduced = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    return fly(node, { y: 8, duration: reduced ? 0 : 160 });
  }
</script>

{#snippet card({ repo: r, bead }: Item)}
  <BeadCard
    {bead}
    beads={repoBeads.get(r)}
    repo={showRepo ? r : ""}
    cardKey={markKey(r, bead.id)}
    open={opened?.repo === r && opened?.id === bead.id}
    mark={marks[markKey(r, bead.id)]}
    linePlace={bead.atMerge ? places.get(markKey(r, bead.id)) : undefined}
    relation={relationOf({ repo: r, id: bead.id }, active)}
    onhover={(node) => trackHover(node, { repo: r, id: bead.id })}
    onopen={() => open(r, bead.id)}
  />
{/snippet}

{#snippet mergeLines()}
  {#each lines as l (l.repo)}<MergeLine line={l.line} repo={showRepo ? l.repo : ""} />{/each}
{/snippet}

{#snippet youCard(it: Item)}
  {@const m = marks[markKey(it.repo, it.bead.id)]}
  <div class="you-item">
    {@render card(it)}
    <CardAct
      bead={it.bead}
      repo={it.repo}
      moving={!!m && !("refused" in m)}
      onact={(what, call) => act(it.repo, it.bead.id, what, call)}
      onopen={() => open(it.repo, it.bead.id)}
    />
  </div>
{/snippet}

{#snippet empty(hint: string)}
  {#if !loadingRepos.length}
    <p class="empty-state">{searching ? `No card matches “${search.trim()}”` : hint}</p>
  {/if}
{/snippet}

{#snippet shapingList(items: Item[])}
  {@const grouped = searching ? { beads: items, groups: [] } : groupShaping(items)}
  {#each grouped.beads as it (it.repo + it.bead.id)}{@render card(it)}{/each}
  {#each grouped.groups as g (g.key)}
    {@const isOpen = expanded.includes(g.key)}
    {@const rel = waitGroupRelation(g, active)}
    {@const caption = `${g.items.length} wait on ${dependencyText(g.blocker, repoBeads.get(g.repo))}`}
    <div class="wait-group">
      <div class="fold wait-fold" use:trackHover={{ repo: g.repo, id: g.blocker.id }}>
        <Button
          variant="quiet" class="name"
          aria-expanded={isOpen}
          title={caption}
          onclick={() => toggleWait(g.key)}
        >
          <span class="chev" class:shut={!isOpen}>▾</span>
          {#if showRepo}<span class="repo">{g.repo}</span>{/if}
          <span class="trunc">{caption}</span>
          {#if rel}<span class="relation-tag">{relationLabels[rel]}</span>{/if}
        </Button>
        <Button
          variant="quiet"
          aria-label="Open {g.blocker.title || g.blocker.id}"
          onclick={() => open(g.repo, g.blocker.id)}
        >Open</Button>
      </div>
      {#if isOpen}
        <div class="wait-items">
          {#each g.items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
        </div>
      {/if}
    </div>
  {/each}
  {#if !items.length}{@render empty("Nothing filed. Plan work with factory plan.")}{/if}
{/snippet}

<svelte:window onkeydown={windowKey} />

<header>
  <div class="header-title">
    <h1>Factory board</h1>
    {#if view && many}
      <select class="repo-picker" aria-label="Show repo" value={repo} onchange={(e) => setRepo(e.currentTarget.value)}>
        <option value="all">All</option>
        {#each view.repos as r (r.name)}<option value={r.name}>{r.name}</option>{/each}
      </select>
    {/if}
  </div>
  {#if !view && key && !failed}
    <div class="goals" aria-hidden="true">
      <span class="skeleton goal-skel"></span>
      <span class="skeleton goal-skel short"></span>
    </div>
  {:else if goals.length}
    <ul class="goals" aria-label="Goals">
      {#each goals as g, i (g.id)}
        <li class="goal" class:focus={i === 0} title={g.goal}>
          {#if i === 0}<span class="focus-dot" aria-hidden="true"></span><span class="sr">Focus: </span>{/if}{g.id}
        </li>
      {/each}
    </ul>
  {/if}
  <div class="header-right">
    {#if key}
      <input
        class="search"
        type="search"
        placeholder="Filter by title or id  /"
        aria-label="Filter cards by title or id"
        aria-keyshortcuts="/"
        bind:value={() => search, setSearch}
        bind:this={searchEl}
        onkeydown={searchKey}
      />
    {/if}
    <span class="live" class:on={live}><span class="dot"></span>{connectionLabel(live, connected)}</span>
  </div>
</header>

{#if !key}
  <p class="empty">Open the link that <code>factory board</code> printed in your terminal: it carries the board's key.</p>
{:else if failed && !view}
  <div class="banner bad">
    <span role="alert">Could not read the board: {failed}</span>
    <button class="is-secondary" type="button" onclick={load}>Retry</button>
  </div>
{:else}
  {#if failed}
    <div class="banner bad">
      <span role="alert">Could not read the board again: {failed}</span>
      <button class="is-secondary" type="button" disabled={reading} onclick={load}>Retry</button>
    </div>
  {/if}
  {#each shown.filter((r) => r.error) as r (r.name)}
    <p class="banner bad">{r.name}: {r.error}</p>
  {/each}
  {#if note}
    <div class="toast" class:bad={note.bad} transition:toastTransition>
      <span role={note.bad ? "alert" : "status"}>{note.text}</span>
      <Button variant="quiet" onclick={dismissNote} aria-label="Dismiss message">✕</Button>
    </div>
  {/if}

  <nav class="strip" class:narrow={opened} aria-label="Pipeline">
    <div class="flow">
      {#each flowCols as s, i (s.col)}
        {#if i > 0}<span class="arrow" aria-hidden="true">→</span>{/if}
        <Button
          class={["stage-btn", { active: picked === s.col }]}
          aria-pressed={picked === s.col}
          disabled={!view}
          onclick={() => pick(s.col)}
        >
          <span class="stage-name">{columnLabels[s.col]}{#if s.sub} <span class="stage-sub">{s.sub}</span>{/if}</span>
          {#if view}
            <span class="stage-count">{counts[s.col]}</span>
          {:else}
            <span class="skeleton num-skel" aria-hidden="true"></span>
          {/if}
        </Button>
      {/each}
    </div>
    <Button
      class={["stage-btn later-btn", { active: picked === "later" }]}
      aria-pressed={picked === "later"}
      disabled={!view}
      onclick={() => pick("later")}
    >
      <span class="stage-name">Later</span>
      {#if view}
        <span class="stage-count">{counts.later}</span>
      {:else}
        <span class="skeleton num-skel" aria-hidden="true"></span>
      {/if}
    </Button>
  </nav>

  <main class="board" class:narrow={opened} aria-busy={!view} tabindex="-1" bind:this={boardEl}>
    <section class="col you" aria-label={columnLabels["needs-you"]}>
      <h2>{columnLabels["needs-you"]} {#if view}<span class="count">{needsYouCount}</span>{/if}</h2>
      {#if !view}
        {#each { length: 3 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
      {:else if needsYou.length || idleGoals.length}
        {#each needsYou as it (it.repo + it.bead.id)}{@render youCard(it)}{/each}
        {#each idleGoals as it (it.repo + "/" + it.goal.id)}
          {@const confirming = answeringGoal[it.repo + "/" + it.goal.id]}
          <div class="goal-ask" role="group" aria-label="Is goal {it.goal.id} done?">
            <p class="head-row">
              {#if showRepo}<span class="repo">{it.repo}</span>{/if}
              <strong>Is goal {it.goal.id} done?</strong>
            </p>
            <p class="title">{it.goal.goal}</p>
            <p class="why">Its work has all closed, and none was filed for a week.</p>
            <div class="actions">
              <Button loading={confirming === true} disabled={confirming !== undefined} onclick={() => goalAnswer(it.repo, it.goal, true)}>Done</Button>
              <Button variant="quiet" loading={confirming === false} disabled={confirming !== undefined} onclick={() => goalAnswer(it.repo, it.goal, false)}>Not yet</Button>
            </div>
          </div>
        {/each}
      {:else if searching && !loadingRepos.length}
        {@render empty("")}
      {:else if !loadingRepos.length}
        <p class="empty-state">
          Nothing needs you{#if next} — next to {next.kind}: <Button class="inline-link" onclick={() => open(next.item.repo, next.item.bead.id)}>{next.item.bead.title}</Button>{:else}.{/if}
        </p>
      {/if}
      {#if loadingRepos.length}
        <p class="empty-state" role="status">Loading {loadingRepos.map((r) => r.name).join(", ")}…</p>
      {/if}
    </section>

    <section class="col rail" aria-label={picked ? columnLabels[picked] : "Pipeline"}>
      {#if !view}
        <div class="band">
          <h2>Building</h2>
          {#each { length: 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
        </div>
        <div class="band">
          <h2>Up next</h2>
          {#each { length: 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
        </div>
        <div class="band">
          <h2>Shaping</h2>
          {#each { length: 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
        </div>
      {:else if !picked}
        <div class="band">
          <h2>Building <span class="count">{building.length}</span></h2>
          {@render mergeLines()}
          {#each building as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !building.length}{@render empty("Nothing being built")}{/if}
        </div>
        <div class="band">
          <h2>Up next <span class="count">{queued.length}</span></h2>
          {#each queued as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !queued.length}{@render empty("Nothing queued")}{/if}
        </div>
        <div class="band">
          <h2>Shaping <span class="count">{shaping.length}</span></h2>
          {@render shapingList(shaping)}
        </div>
      {:else}
        <div class="rail-head">
          <h2>
            {columnLabels[picked]}{#if picked === "done"} <span class="sub">last 7 days</span>{/if}
            <span class="count">{counts[picked]}</span>
          </h2>
          <Button variant="quiet" class="back" onclick={() => setStage(null)}>Overview</Button>
        </div>
        {#if picked === "building"}
          {@render mergeLines()}
          {#each building as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !building.length}{@render empty("Nothing being built")}{/if}
        {:else if picked === "queued"}
          {#each queued as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !queued.length}{@render empty("Nothing queued")}{/if}
        {:else if picked === "shaping"}
          {@render shapingList(shaping)}
        {:else if picked === "done"}
          {#each done as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !done.length}{@render empty("Nothing finished in the last 7 days")}{/if}
        {:else if picked === "later"}
          {@const ordered = orderLater(later)}
          {@const n = ordered.stale.length}
          {#if n}
            <div class="stale">
              {#if droppingStale}
                <Confirm
                  message={`This drops ${n} ${n === 1 ? "bead" : "beads"} untouched for 2 weeks. Reopen them in bd to bring them back.`}
                  label={`Drop ${n}`}
                  loading={busyStale}
                  error={staleError}
                  onconfirm={() => dropStale(ordered.stale)}
                  oncancel={() => (droppingStale = false)}
                  opener={() => staleButton}
                />
              {:else}
                <Button variant="quiet" bind:element={staleButton} disabled={busyStale} onclick={() => { staleError = ""; droppingStale = true; }}>Drop {n} untouched for 2 weeks</Button>
              {/if}
            </div>
          {/if}
          {#each ordered.ordered as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !later.length}{@render empty("Nothing set aside")}{/if}
        {/if}
      {/if}
    </section>
  </main>

  {#if opened}
    {@const o = opened}
    {#key o.repo + "/" + o.id}
      <Panel
        repo={o.repo}
        id={o.id}
        mark={marks[markKey(o.repo, o.id)]}
        onBoard={repoBeads.get(o.repo)?.get(o.id)}
        boardRead={readVersions.get(o.repo) ?? 0}
        beads={repoBeads.get(o.repo)}
        onopen={(id) => open(o.repo, id)}
        onclose={close}
        onsaid={say}
        onmove={(s) => moved(o.repo, o.id, s)}
      />
    {/key}
  {/if}
{/if}
