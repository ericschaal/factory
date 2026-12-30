<script lang="ts">
  import Button from "./Button.svelte";
  import Confirm from "./Confirm.svelte";
  import Icon from "./Icon.svelte";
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
  import Dependencies from "./Dependencies.svelte";
  import { dependencies, matchingGroups } from "./dependencies";
  import MergeLine from "./MergeLine.svelte";
  import Usage from "./Usage.svelte";
  import { mergeLine } from "./mergeline";
  import CardAct from "./CardAct.svelte";
  import Panel from "./Panel.svelte";
  import { fly } from "svelte/transition";
  import { toastTimeout } from "./toast";
  import { boardTitle, connectionLabel, outdated } from "./board-status";
  import { announcedVersion, onAnnounce, goalAnswerShown, readTimeout } from "./reads";
  import { inTextField, matches } from "./search";

  import { format, parse, type BoardView, type Stage } from "./route";
  type Item = { repo: string; bead: Bead };

  const stages: Stage[] = ["shaping", "queued", "building", "done", "later"];
  const overview: Stage[] = ["building", "queued", "shaping"];
  const emptyStage = {
    building: "No builds in progress",
    queued: "Nothing queued",
    shaping: "Nothing filed",
    done: "Nothing finished in the last 7 days",
    later: "Nothing set aside",
  };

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
  let opened = $state<{ repo: string; id: string; compose?: boolean } | null>(initialRoute.bead ?? null);
  let hovered = $state.raw<{ repo: string; id: string } | null>(null);
  let focused = $state.raw<{ repo: string; id: string } | null>(null);
  let picked = $state<Stage | null>(initialRoute.stage ?? null);
  let page = $state<BoardView | undefined>(initialRoute.view);
  let listChoice = $state<boolean>();
  let viewportWidth = $state(window.innerWidth);
  const list = $derived(listChoice ?? viewportWidth < 740);
  let now = $state(Date.now());
  let expanded = $state<string[]>([]);
  let search = $state("");
  let searchEl = $state<HTMLInputElement>();
  const searching = $derived(search.trim() !== "");
  // Set when `/` closes the panel that covers the search box, so the box
  // takes focus once the panel has gone.
  let searchAfterClose = false;
  let focusAfterClose: string | undefined;

  // A new search shows other beads, so an open bulk-drop confirmation closes.
  async function setSearch(text: string) {
    search = text;
    resetScroll();
    droppingStale = false;
    if (page && text.trim()) {
      await tick();
      boardEl?.querySelector(".hit")?.scrollIntoView?.({ block: "nearest", inline: "nearest" });
    }
  }

  function clearSearch() {
    setSearch("");
    searchEl?.focus();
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
  let railEl = $state<HTMLElement>();
  let decisionsEl = $state<HTMLElement>();

  function resetScroll(includeDecisions = true) {
    if (boardEl) boardEl.scrollTop = 0;
    if (railEl) railEl.scrollTop = 0;
    if (includeDecisions && decisionsEl) decisionsEl.scrollTop = 0;
  }

  let closing = false;

  function writeRoute(push = false) {
    const hash = format({
      key,
      bead: opened ?? undefined,
      stage: picked ?? undefined,
      view: page,
      repo: view ? repo : requestedRepo,
    });
    if (push) history.pushState({ boardPanel: true }, "", hash);
    else history.replaceState(history.state, "", hash);
  }

  function open(r: string, id: string, compose = false) {
    const push = !opened;
    if (push) opener = { el: document.activeElement, key: markKey(r, id) };
    opened = { repo: r, id, compose };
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
      page = route.view;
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
    if (focusAfterClose) {
      focusInView(focusAfterClose);
      focusAfterClose = undefined;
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
      now = Date.now();
      marks = shownMarks(marks, readVersions);
      dropShownGoalMarks(v);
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
    const timer = setInterval(() => (now = Date.now()), 30_000);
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
      clearInterval(timer);
      window.removeEventListener("popstate", readRoute);
    };
  });

  const shown = $derived(view ? view.repos.filter((r) => repo === "all" || r.name === repo) : []);
  const loadingRepos = $derived(shown.filter((r) => r.read === 0 && !r.error));
  const merges = $derived(new Map(view?.repos.map((r) => [r.name, mergeLine(r, now)])));
  const found = $derived(
    searching
      ? shown.map((r) => ({
          ...r,
          beads: r.beads.filter((b) => matches(b, search, merges.get(r.name)?.byID.get(b.id)?.row)),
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
  const allMergeActions = $derived(shown.flatMap((r) =>
    merges.get(r.name)?.attention.map((row) => ({ repo: r.name, row })) ?? [],
  ));
  const mergeActions = $derived(allMergeActions.filter(({ repo, row }) => matches(row, search, repoBeads.get(repo)?.get(row.id))));
  const needsYouCount = $derived(needsYou.length + idleGoals.length);
  // The tab counts everything that needs the lead, whatever the search hides.
  const allNeedsYouCount = $derived(
    shown.reduce((n, r) => n + r.beads.filter((b) => b.column === "needs-you").length, 0)
      + idleGoalsOf(shown).length + allMergeActions.length,
  );
  $effect(() => {
    document.title = boardTitle(allNeedsYouCount);
  });
  // The goals answered from the board, by markKey: the answer, and once the
  // server took it, the board version that shows it.
  type GoalMark = { repo: string; id: string; done: boolean; version?: number };
  let goalMarks = $state<Record<string, GoalMark>>({});

  async function goalAnswer(r: string, g: Goal, done: boolean) {
    const k = markKey(r, g.id);
    if (k in goalMarks) return;
    goalMarks[k] = { repo: r, id: g.id, done };
    let res: Result;
    try {
      res = await answerGoal(r, g.id, done);
    } catch (e) {
      res = { error: String(e) };
    }
    if (res.error || res.version === undefined) delete goalMarks[k];
    else {
      goalMarks[k] = { repo: r, id: g.id, done, version: res.version };
      dropShownGoalMarks(view);
    }
    say(res.message ?? res.error ?? "", !!res.error);
    if (!res.error) load();
  }

  function dropShownGoalMarks(v: View | null) {
    for (const [k, m] of Object.entries(goalMarks)) {
      if (m.version !== undefined && goalAnswerShown({ ...m, version: m.version }, v)) delete goalMarks[k];
    }
  }
  const networks = $derived(shown.map((r) => ({ repo: r.name, ...dependencies(r.beads) })));
  const graphs = $derived(networks.flatMap(({ repo, nodes, groups }) => {
    const matched = matchingGroups(groups, search);
    const waiting = matched.reduce((sum, group) => sum + group.waiting, 0);
    return waiting ? [{ repo, nodes, groups: matched, waiting }] : [];
  }).sort((a, b) => b.waiting - a.waiting));
  const waitingCount = $derived(graphs.reduce((sum, g) => sum + g.waiting, 0));
  const lines = $derived(found.flatMap((r) => {
    const line = merges.get(r.name);
    return line && r.beads.some((b) => b.atMerge) ? [line] : [];
  }));
  const mergeCount = $derived(found.reduce((n, r) => n + r.beads.filter((b) => b.atMerge).length, 0));
  const uncertain = $derived(lines.find((l) => l.stale || l.held.length || l.pending.length));
  function mergeOrder({ repo, bead }: Item) {
    return merges.get(repo)?.byID.get(bead.id)?.row?.place ?? Number.MAX_SAFE_INTEGER;
  }
  const building = $derived(itemsOf("building").sort((a, b) =>
    mergeOrder(a) - mergeOrder(b) || compareBuilding(a.bead, b.bead),
  ));
  const queued = $derived(itemsOf("queued").sort((a, b) => compareQueued(a.bead, b.bead)));
  const waiting = $derived(queued.filter((it) => it.bead.waitsOn?.length));
  const shaping = $derived(itemsOf("shaping"));
  const later = $derived(itemsOf("later").sort((a, b) => compareBeads(a.bead, b.bead)));
  const done = $derived(itemsOf("done").sort((a, b) => b.bead.updated.localeCompare(a.bead.updated)));
  const next = $derived(nextToLand(building, queued));
  const pipeline = $derived({ building, queued, shaping, done, later });
  const resultCount = $derived(needsYouCount + stages.reduce((sum, stage) => sum + counts[stage], 0));
  const bands = $derived.by((): Stage[] => {
    if (picked) return [picked];
    if (!searching) return overview;
    const all: Stage[] = [...overview, "done", "later"];
    return all.filter((stage) => counts[stage]);
  });
  const repoErrors = $derived(shown.filter((r) => r.error));
  const settled = $derived(!!view && !loadingRepos.length && !failed && !repoErrors.length);
  const clear = $derived(settled && !needsYouCount && !searching);

  const active = $derived.by(() => {
    const ref = opened ?? hovered ?? focused;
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
    function focus() {
      focused = ref;
    }
    function blur() {
      if (focused === ref) focused = null;
    }
    node.addEventListener("mouseenter", enter);
    node.addEventListener("mouseleave", leave);
    node.addEventListener("focusin", focus);
    node.addEventListener("focusout", blur);
    return {
      destroy() {
        leave();
        blur();
        node.removeEventListener("mouseenter", enter);
        node.removeEventListener("mouseleave", leave);
        node.removeEventListener("focusin", focus);
        node.removeEventListener("focusout", blur);
      },
    };
  }

  function setStage(stage: Stage | null, target?: BoardView) {
    picked = stage;
    page = target;
    resetScroll(false);
    droppingStale = false;
    writeRoute();
  }

  function focusInView(selector: string) {
    const target = boardEl?.querySelector<HTMLElement>(selector) ?? boardEl;
    target?.focus({ preventScroll: true });
    target?.scrollIntoView?.({ block: "nearest", inline: "center" });
  }

  async function showContext(target: BoardView, r: string, id?: string) {
    if (repo !== "all" && repo !== r) setRepo(r);
    if (searching && id && !found.some((row) => row.name === r && row.beads.some((b) => b.id === id))) setSearch("");
    setStage(null, target);
    const selector = id ? `[data-key="${CSS.escape(markKey(r, id))}"]` : `#${CSS.escape("line-" + r)}`;
    if (opened) {
      focusAfterClose = selector;
      close();
    } else {
      await tick();
      focusInView(selector);
    }
  }

  function setRepo(name: string) {
    requestedRepo = name === "all" ? undefined : name;
    resetScroll();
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
    showId={searching}
    cardKey={markKey(r, bead.id)}
    open={opened?.repo === r && opened?.id === bead.id}
    mark={marks[markKey(r, bead.id)]}
    merges={merges.get(r)}
    relation={relationOf({ repo: r, id: bead.id }, active)}
    onhover={(node) => trackHover(node, { repo: r, id: bead.id })}
    onopen={() => open(r, bead.id)}
    onrelated={(id) => open(r, id)}
    ondependencies={() => showContext("dependencies", r, bead.id)}
    onmerge={() => showContext("merge", r, bead.id)}
  />
{/snippet}

{#snippet mergeLines()}
  {#each lines as l (l.repo)}
    <button class="merge-summary" class:warning={l.stale || l.held.length} onclick={() => showContext("merge", l.repo)}>
      <Icon name="merge" size={18} />
      <span>
        <strong>{showRepo ? `${l.repo} · Merge line` : "Merge line"}</strong>
        <span class="totals">{l.line.length} in line{l.outside.length ? ` · ${l.outside.length} outside` : ""}</span>
        <span class="summary">{l.summary}</span>
      </span>
      <Icon name="right" />
    </button>
  {/each}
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
      onopen={(compose) => open(it.repo, it.bead.id, compose)}
    />
  </div>
{/snippet}

{#snippet empty(stage: Stage)}
  {#if settled}
    <div class="empty-state">
      {#if searching}
        <p>No matches in {columnLabels[stage]}</p>
        <Button variant="secondary" onclick={() => setStage(null)}>Show all matches ({resultCount})</Button>
      {:else}
        <p>{emptyStage[stage]}</p>
        {#if stage === "shaping"}<p>Plan work with <code>factory plan</code>.</p>{/if}
      {/if}
    </div>
  {/if}
{/snippet}

{#snippet shapingList(items: Item[])}
  {@const grouped = searching ? { beads: items, groups: [] } : groupShaping(items)}
  {#each grouped.beads as it (markKey(it.repo, it.bead.id))}{@render card(it)}{/each}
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
          {#each g.items as it (markKey(it.repo, it.bead.id))}{@render card(it)}{/each}
        </div>
      {/if}
    </div>
  {/each}
{/snippet}

{#snippet decisions()}
  {#if !view}
    {#each { length: 3 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
  {:else}
    {#if mergeActions.length}{@render mergeRequests()}{/if}
    {#each needsYou as it (markKey(it.repo, it.bead.id))}{@render youCard(it)}{/each}
    {#each idleGoals as it (markKey(it.repo, it.goal.id))}
      {@const answered = goalMarks[markKey(it.repo, it.goal.id)]}
      <div class="goal-ask" role="group" aria-label="Is goal {it.goal.id} done?">
        <p class="head-row">
          {#if showRepo}<span class="repo">{it.repo}</span>{/if}
          <strong>Is goal {it.goal.id} done?</strong>
        </p>
        <p class="title">{it.goal.goal}</p>
        <p class="why">Its work has all closed, and none was filed for a week.</p>
        <div class="actions">
          <Button loading={answered?.done === true} disabled={!!answered} onclick={() => goalAnswer(it.repo, it.goal, true)}>Done</Button>
          <Button variant="quiet" loading={answered?.done === false} disabled={!!answered} onclick={() => goalAnswer(it.repo, it.goal, false)}>Not yet</Button>
        </div>
      </div>
    {/each}
  {/if}
{/snippet}

{#snippet mergeRequests()}
  <div class="merge-requests">
    {#if mergeActions.length > 1}
      <button onclick={() => setStage(null, "merge")}>
        <Icon name="merge" size={18} />
        <strong>{mergeActions.length} PRs need your attention</strong>
        <span>Review merge lines</span>
        <Icon name="right" />
      </button>
    {:else}
      {@const {repo, row} = mergeActions[0]}
      <button onclick={() => showContext("merge", repo, row.id)}>
        <Icon name="merge" size={18} />
        <strong>{row.next}</strong>
        <span>{repo} {row.pr} · {row.title}</span>
        <Icon name="right" />
      </button>
    {/if}
  </div>
{/snippet}

{#snippet stageCards(stage: Stage)}
  {#if !view}
    {#each { length: 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
  {:else if !counts[stage]}
    {@render empty(stage)}
  {:else if stage === "shaping"}
    {@render shapingList(shaping)}
  {:else if stage === "queued" && waiting.length}
    {#each queued.filter((it) => !it.bead.waitsOn?.length) as it (markKey(it.repo, it.bead.id))}
      {@render card(it)}
    {/each}
    <h3 class="queue-group"><Icon name="dependencies" />Waiting on other work <span>{waiting.length}</span></h3>
    {#each waiting as it (markKey(it.repo, it.bead.id))}{@render card(it)}{/each}
  {:else if stage === "later"}
    {@const ordered = orderLater(later)}
    {@const n = ordered.stale.length}
    {#if picked === "later" && n}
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
    {#each ordered.ordered as it (markKey(it.repo, it.bead.id))}{@render card(it)}{/each}
  {:else}
    {#if stage === "building"}{@render mergeLines()}{/if}
    {#each pipeline[stage] as it (markKey(it.repo, it.bead.id))}{@render card(it)}{/each}
  {/if}
{/snippet}

<svelte:window onkeydown={windowKey} bind:innerWidth={viewportWidth} />

{#snippet heading(col: Stage | "needs-you", title = columnLabels[col])}
  <h2>
    <Icon name={col} size={19} />
    {title}
    {#if view}<span class="count">{col === "needs-you" ? needsYouCount + mergeActions.length : counts[col]}</span>{/if}
    {#if col === "done"}<span class="sub">Last 7 days</span>{/if}
  </h2>
{/snippet}

<div class="workspace">
  {#if view}
    <Button class="skip" onclick={() => boardEl?.focus()}>Skip to board</Button>
  {/if}
  <header class="masthead">
    <div class="header-title">
      <h1>Factory board</h1>
      {#if view && many}
        <select class="repo-picker" aria-label="Show repo" value={repo} onchange={(e) => setRepo(e.currentTarget.value)}>
          <option value="all">All repos</option>
          {#each view.repos as r (r.name)}<option value={r.name}>{r.name}</option>{/each}
        </select>
        <Icon name="down" />
      {/if}
    </div>
    {#if goals.length}
      <ul class="goals" aria-label="Goals">
        {#each goals as g, i (g.id)}
          <li class="goal" class:focus={i === 0} title={g.goal}>
            {#if i === 0}<span class="focus-dot"></span><span class="sr">Focus: </span>{/if}{g.id}
          </li>
        {/each}
      </ul>
    {/if}
    {#if key}
      <div class="header-right">
        {#if page !== "usage"}
        <div class="search">
          <Icon name="search" size={18} />
          <input
            type="search"
            name="filter"
            autocomplete="off"
            spellcheck="false"
            placeholder="Title, ID, PR or source…"
            aria-label="Filter cards by title, ID, pull request or source"
            aria-keyshortcuts="/"
            bind:value={() => search, setSearch}
            bind:this={searchEl}
            onkeydown={searchKey}
          />
          {#if search}
            <Button variant="quiet" aria-label="Clear filter" onclick={clearSearch}>
              <Icon name="close" />
            </Button>
          {:else}
            <kbd aria-hidden="true">/</kbd>
          {/if}
        </div>
        {/if}
        <span class="live" class:on={live} role="status"><span class="dot"></span>{connectionLabel(live, connected)}</span>
      </div>
    {/if}
  </header>

  {#if !key}
    <main class="blank">
      <Icon name="overview" size={28} />
      <h2>Open your board</h2>
      <p>Use the link printed by <code>factory board</code> in your terminal. It includes the board’s key.</p>
    </main>
  {:else if failed && !view}
    <div class="banner bad">
      <span role="alert">Could not read the board: {failed}</span>
      <Button variant="secondary" onclick={load}>Retry</Button>
    </div>
  {:else}
    <nav class="strip" aria-label="Pipeline">
      <Button class="stage-btn" aria-pressed={!picked && !page} disabled={!view} onclick={() => setStage(null)}>
        <Icon name="overview" />
        Overview
      </Button>
      {#each stages as stage (stage)}
        <Button
          class="stage-btn"
          aria-pressed={picked === stage}
          disabled={!view}
          onclick={() => setStage(picked === stage ? null : stage)}
        >
          <Icon name={stage} />
          {columnLabels[stage]}
          {#if view}
            <span class="count">{counts[stage]}</span>
          {:else}
            <span class="skeleton num-skel" aria-hidden="true"></span>
          {/if}
          {#if stage === "done"}<span class="sub">Last 7 days</span>{/if}
        </Button>
      {/each}
      <div class="views">
        <Button class="stage-btn" aria-pressed={page === "dependencies"} disabled={!view} onclick={() => setStage(null, "dependencies")}>
          <Icon name="dependencies" />
          Dependencies
          {#if view}<span class="count">{waitingCount}<span class="sr"> waiting</span></span>{/if}
        </Button>
        <Button class={["stage-btn", { attention: mergeActions.length }]} aria-pressed={page === "merge"} disabled={!view} onclick={() => setStage(null, "merge")}>
          <Icon name={mergeActions.length ? "alarm" : "merge"} />
          Merge line
          {#if view}<span class="count">{mergeCount}</span>{/if}
          {#if mergeActions.length}
            <span class="sr">{mergeActions.length} {mergeActions.length === 1 ? "needs" : "need"} your attention</span>
          {/if}
        </Button>
        <Button class="stage-btn" aria-pressed={page === "usage"} disabled={!view} onclick={() => setStage(null, "usage")}>
          <Icon name="usage" />Usage
        </Button>
      </div>
    </nav>

    {#if failed || loadingRepos.length || repoErrors.length}
      <div class="notices">
        {#if failed}
          <div class="banner bad">
            <span role="alert">Could not refresh the board: {failed}</span>
            <Button variant="secondary" disabled={reading} onclick={load}>Retry</Button>
          </div>
        {/if}
        {#each repoErrors as r (r.name)}
          <p class="banner bad" role="alert">{r.name}: {r.error}</p>
        {/each}
        {#if loadingRepos.length}
          <p class="banner loading" role="status"><span class="spin" aria-hidden="true"></span>Loading {loadingRepos.map((r) => r.name).join(", ")}…</p>
        {/if}
      </div>
    {/if}

    {#if !page && searching && resultCount}
      <p class="sr" role="status">{resultCount} {resultCount === 1 ? "match" : "matches"} across all stages</p>
    {/if}
    <main class="board" class:insights={page} class:filtered={picked} class:clear={clear && !page} aria-busy={!view} tabindex="-1" bind:this={boardEl}>
      {#if page === "usage"}
        <Usage repos={shown} />
      {:else if page === "dependencies"}
        <div class="report">
          <div class="report-title">
            <h2><Icon name="dependencies" size={22} />Dependencies</h2>
            {#if graphs.length}
              <p role="status">{waitingCount} waiting{searching ? " in matching groups" : ""}</p>
              <div class="switch" role="group" aria-label="Dependency layout">
                <Button aria-pressed={!list} onclick={() => listChoice = false}><Icon name="dependencies" />Graph</Button>
                <Button aria-pressed={list} onclick={() => listChoice = true}><Icon name="list" />List</Button>
              </div>
            {/if}
          </div>
          {#if graphs.length && !list}
            <div class="legend">Prerequisite <Icon name="arrow" size={18} /> Waiting work</div>
          {/if}
          {#each graphs as graph (graph.repo)}
            <Dependencies {...graph} {search} {list} merges={merges.get(graph.repo)}
              opened={opened?.repo === graph.repo ? opened.id : undefined} onopen={(id) => open(graph.repo, id)} />
          {:else}
            {#if settled}
              <div class="blank">
                <Icon name="dependencies" size={28} />
                <h2 aria-live="polite">{searching ? "No matching dependencies" : "No open dependencies"}</h2>
                {#if searching}
                  <Button variant="secondary" onclick={clearSearch}>Clear search</Button>
                {:else}
                  <p>Nothing on the board is waiting on another card.</p>
                  <Button variant="secondary" onclick={() => setStage(null)}>Back to overview</Button>
                {/if}
              </div>
            {/if}
          {/each}
        </div>
      {:else if page === "merge"}
        <div class="report">
          <div class="report-title">
            <h2><Icon name="merge" size={22} />Merge line</h2>
            {#if lines.length && searching}<p role="status">Showing the full line for matching PRs</p>{/if}
          </div>
          {#each lines as data (data.repo)}
            <MergeLine {data} {search} beads={repoBeads.get(data.repo)}
              opened={opened?.repo === data.repo ? opened.id : undefined} onopen={(id) => open(data.repo, id)}
              ondependencies={(id) => showContext("dependencies", data.repo, id)} />
          {:else}
            {#if settled}
              <div class="blank">
                <Icon name="merge" size={28} />
                <h2 aria-live="polite">{searching ? "No matching PRs at merge" : "No PRs at merge"}</h2>
                {#if searching}
                  <Button variant="secondary" onclick={clearSearch}>Clear search</Button>
                {:else}
                  <p>PRs appear here when they reach the merge stage.</p>
                  {#if building.length}<Button variant="secondary" onclick={() => setStage("building")}>See builds ({building.length})</Button>{/if}
                {/if}
              </div>
            {/if}
          {/each}
        </div>
      {:else if settled && !resultCount && (searching || !picked)}
        <div class="blank">
          {#if searching}
            <Icon name="search" size={28} />
            <h2 aria-live="polite">No card matches “{search.trim()}”</h2>
            <Button variant="secondary" onclick={clearSearch}>Clear search</Button>
          {:else}
            <Icon name="done" size={28} />
            <h2>Nothing needs you</h2>
            <p>Start planning work with <code>factory plan</code> in your terminal.</p>
          {/if}
        </div>
      {:else}
        {#if !searching || needsYouCount}
          <section class="col you" aria-label={columnLabels["needs-you"]} bind:this={decisionsEl}>
            {#if clear && mergeActions.length}
              {@render mergeRequests()}
            {:else if clear && uncertain}
              <div class="all-clear uncertain">
                <Icon name="later" size={18} />
                <strong>{uncertain.stale ? "Merge status may be out of date" : uncertain.held.length ? "Merge line on hold" : "Awaiting a merge update"}</strong>
                <Button class="inline-link" onclick={() => showContext("merge", uncertain.repo)}>View {uncertain.repo} merge line</Button>
              </div>
            {:else if clear}
              <div class="all-clear">
                <Icon name="done" size={18} />
                <strong>Nothing needs you</strong>
                {#if lines.length}
                  <Button class="inline-link" onclick={() => setStage(null, "merge")}>{mergeCount} at merge</Button>
                {:else if next && (next.kind === "merge" || next.item.bead.place)}
                  <span>{next.kind === "merge" ? "Furthest along" : "Next to start"}</span>
                  <Button class="inline-link" onclick={() => open(next.item.repo, next.item.bead.id)}>{next.item.bead.title}</Button>
                {/if}
              </div>
            {:else}
              {@render heading("needs-you")}
              {@render decisions()}
            {/if}
          </section>
        {/if}

        {#if bands.length}
          <section class="col rail" aria-label={picked ? columnLabels[picked] : "Pipeline"} bind:this={railEl}>
            {#each bands as stage (stage)}
              <div class="band">
                {@render heading(stage, !picked && stage === "queued" && !waiting.length ? "Up next" : columnLabels[stage])}
                {@render stageCards(stage)}
              </div>
            {/each}
          </section>
        {/if}
      {/if}
    </main>
  {/if}
</div>

{#if note}
  <div class="toast" class:bad={note.bad} transition:toastTransition>
    <span role={note.bad ? "alert" : "status"}>{note.text}</span>
    <Button variant="quiet" onclick={dismissNote} aria-label="Dismiss message"><Icon name="close" /></Button>
  </div>
{/if}

{#if key && !(failed && !view) && opened}
  {@const o = opened}
  {#key o.repo + "/" + o.id}
    <Panel
      repo={o.repo}
      id={o.id}
      bind:compose={o.compose}
      mark={marks[markKey(o.repo, o.id)]}
      onBoard={repoBeads.get(o.repo)?.get(o.id)}
      boardRead={readVersions.get(o.repo) ?? 0}
      beads={repoBeads.get(o.repo)}
      merges={merges.get(o.repo)}
      ondependencies={page !== "dependencies" && networks.some((g) => g.repo === o.repo && g.nodes.has(o.id))
        ? () => showContext("dependencies", o.repo, o.id) : undefined}
      onmerge={page !== "merge" && merges.get(o.repo)?.byID.has(o.id)
        ? () => showContext("merge", o.repo, o.id) : undefined}
      onopen={(id) => open(o.repo, id)}
      onclose={close}
      onsaid={say}
      onmove={(s) => moved(o.repo, o.id, s)}
    />
  {/key}
{/if}
