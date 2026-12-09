<script lang="ts">
  import { onMount } from "svelte";
  import { board, dropMany, key, select, type Bead, type Result, type View } from "./api";
  import { compareRank, nextKey, orderParked, relationOf } from "./graph";
  import BeadCard from "./BeadCard.svelte";
  import Panel from "./Panel.svelte";

  const titles: Record<string, string> = {
    backlog: "Backlog",
    selected: "Selected",
    building: "Building",
    done: "Done",
  };

  let view = $state<View | null>(null);
  let failed = $state("");
  let live = $state(false);
  let repo = $state("all");
  let note = $state<{ text: string; bad: boolean } | null>(null);
  let dragging = $state<{ repo: string; bead: Bead } | null>(null);
  let over = $state(false);
  let opened = $state<{ repo: string; id: string } | null>(null);
  let hovered = $state<{ repo: string; id: string } | null>(null);
  let version = $state(0);

  // A read that returns after a later one is dropped: it would put the
  // board back as it was.
  let reads = 0;
  let shownRead = 0;
  async function load() {
    const n = ++reads;
    try {
      const v = await board();
      if (n < shownRead) return;
      shownRead = n;
      view = v;
      // A select shows as done once a read that started after it returns.
      moving = Object.fromEntries(Object.entries(moving).filter(([, after]) => n <= after));
      failed = "";
      version++;
    } catch (e) {
      if (n >= shownRead) failed = String(e);
    }
  }

  // A burst of events reads the board once.
  let pending: ReturnType<typeof setTimeout> | undefined;
  function soon() {
    clearTimeout(pending);
    pending = setTimeout(load, 300);
  }

  onMount(() => {
    if (!key) return;
    load();
    const es = new EventSource("/api/events");
    es.onopen = () => (live = true);
    es.onerror = () => (live = false);
    es.onmessage = soon;
    // Changes that write no event, such as a hand edit in bd.
    const slow = setInterval(load, 30_000);
    return () => {
      es.close();
      clearInterval(slow);
    };
  });

  const shown = $derived(view ? view.repos.filter((r) => repo === "all" || r.name === repo) : []);
  const many = $derived((view?.repos.length ?? 0) > 1);

  type Item = { repo: string; bead: Bead };
  type Group = { key: string; repo?: string; epic?: string; title: string; items: Item[] };

  // What needs the lead comes first: an answer, then questions, then ready.
  const urgency: Record<string, number> = { alarm: 0, ask: 1, act: 2 };
  const rank = (b: Bead) => (b.needs ? (urgency[b.tone ?? ""] ?? 3) : 4);

  // Beads being selected: they show in Selected at once, and go back with
  // the reason if the factory refuses. Each maps to the last read started
  // before the select returned (Infinity while it is out).
  let moving = $state<Record<string, number>>({});
  const columnOf = (r: string, b: Bead) => (`${r}/${b.id}` in moving ? "selected" : b.column);

  async function selectBead(r: string, b: Bead): Promise<Result> {
    const k = `${r}/${b.id}`;
    moving = { ...moving, [k]: Infinity };
    const res = await select(r, b);
    if (res.error) {
      const { [k]: _, ...rest } = moving;
      moving = rest;
    } else {
      moving = { ...moving, [k]: reads };
    }
    return res;
  }

  const next = $derived(nextKey(shown, columnOf));
  const active = $derived.by(() => {
    const ref = hovered ?? opened;
    if (!ref) return null;
    const r = shown.find((x) => x.name === ref.repo);
    const b = r?.beads.find((x) => x.id === ref.id);
    return b ? { repo: ref.repo, bead: b } : null;
  });

  function inColumn(col: string): Item[] {
    const items = shown.flatMap((r) => r.beads.filter((b) => columnOf(r.name, b) === col).map((b) => ({ repo: r.name, bead: b })));
    return items.sort((a, b) => rank(a.bead) - rank(b.bead) || compareRank(a.bead, b.bead));
  }

  // The rest of the Backlog by epic: each epic with its beads, then the
  // beads in none.
  function byEpic(items: Item[]): Group[] {
    const groups = new Map<string, Group>();
    const loose: Item[] = [];
    for (const it of items) {
      const parent = it.bead.parent;
      if (!parent) {
        loose.push(it);
        continue;
      }
      const key = `${it.repo}/${parent}`;
      const g = groups.get(key) ?? { key, repo: it.repo, epic: parent, title: it.bead.epic || parent, items: [] };
      g.items.push(it);
      groups.set(key, g);
    }
    for (const g of groups.values())
      g.items.sort((a, b) => a.bead.priority - b.bead.priority || a.bead.title.localeCompare(b.bead.title, undefined, { numeric: true }));
    const out = [...groups.values()].sort((a, b) => a.title.localeCompare(b.title));
    if (loose.length) out.push({ key: "", title: "No epic", items: loose });
    return out;
  }

  // Collapsed epic groups, kept across visits.
  let folded = $state<string[]>(JSON.parse(localStorage.getItem("folded") ?? "[]"));
  function fold(key: string) {
    folded = folded.includes(key) ? folded.filter((k) => k !== key) : [...folded, key];
    localStorage.setItem("folded", JSON.stringify(folded));
  }

  // Parked beads stay folded unless the lead opens them.
  let parkedOpen = $state(localStorage.getItem("parkedOpen") === "1");
  function toggleParked() {
    parkedOpen = !parkedOpen;
    localStorage.setItem("parkedOpen", parkedOpen ? "1" : "0");
  }

  // Dropping the stale parked beads asks once more, naming how many it closes.
  let droppingStale = $state(false);
  let busyStale = $state(false);
  async function dropStale(stale: Item[]) {
    busyStale = true;
    const res = await dropMany(stale.map((it) => ({ repo: it.repo, id: it.bead.id, seen: it.bead.seen ?? "" })));
    busyStale = droppingStale = false;
    say(res.message ?? res.error ?? "", !!res.error);
    await load();
  }

  const doneShown = 5;
  let allDone = $state(false);
  function latest(items: Item[]) {
    const sorted = [...items].sort((a, b) => b.bead.updated.localeCompare(a.bead.updated));
    return allDone ? sorted : sorted.slice(0, doneShown);
  }

  function say(text: string, bad = false) {
    note = text ? { text, bad } : null;
  }

  // A bead dropped on Selected is selected, unless selecting it allows
  // risks: the panel shows them first.
  async function onDrop(e: DragEvent) {
    e.preventDefault();
    over = false;
    const d = dragging;
    dragging = null;
    if (!d?.bead.selectable) return;
    if (d.bead.risks?.length) {
      opened = { repo: d.repo, id: d.bead.id };
      return;
    }
    const res = await selectBead(d.repo, d.bead);
    say(res.message ?? res.error ?? "", !!res.error);
    await load();
  }
</script>

{#snippet card({ repo: r, bead }: Item)}
  <BeadCard
    {bead}
    repo={many ? r : ""}
    pending={`${r}/${bead.id}` in moving}
    open={opened?.repo === r && opened?.id === bead.id}
    next={next === `${r}/${bead.id}`}
    relation={relationOf({ repo: r, id: bead.id }, active)}
    onhover={(on) => {
      if (on) hovered = { repo: r, id: bead.id };
      else if (hovered?.repo === r && hovered?.id === bead.id) hovered = null;
    }}
    ondragstart={() => {
      hovered = null;
      dragging = { repo: r, bead };
    }}
    ondragend={() => {
      dragging = null;
      over = false;
    }}
    onopen={() => (opened = { repo: r, id: bead.id })}
  />
{/snippet}

<header>
  <h1>Factory board</h1>
  {#if view && many}
    <label>
      Repo
      <select bind:value={repo}>
        <option value="all">All</option>
        {#each view.repos as r (r.name)}<option value={r.name}>{r.name}</option>{/each}
      </select>
    </label>
  {/if}
  <span class="live" class:on={live}><span class="dot"></span>{live ? "Live" : "Reconnecting…"}</span>
</header>

{#if !key}
  <p class="empty">Open the link that <code>factory board</code> printed in your terminal: it carries the board's key.</p>
{:else if failed && !view}
  <p class="empty bad">Could not read the board: {failed}</p>
{:else}
  {#if failed}<p class="banner bad" role="alert">Could not read the board again: {failed}</p>{/if}
  {#each shown.filter((r) => r.error) as r (r.name)}
    <p class="banner bad">{r.name}: {r.error}</p>
  {/each}
  {#if note}
    <p class="banner" class:bad={note.bad} role="status">
      <span>{note.text}</span>
      <button class="quiet" onclick={() => (note = null)} aria-label="Dismiss">✕</button>
    </p>
  {/if}
  <main class:narrow={opened} aria-busy={!view}>
    {#each view?.columns ?? Object.keys(titles) as col (col)}
      {@const items = view ? inColumn(col) : []}
      <section
        class="col"
        class:target={col === "selected" && dragging?.bead.selectable}
        class:over={col === "selected" && over}
        aria-label={titles[col]}
        ondragover={(e) => {
          if (col === "selected" && dragging?.bead.selectable && !dragging.bead.toApprove?.length) {
            e.preventDefault();
            over = true;
          }
        }}
        ondragleave={() => (over = false)}
        ondrop={col === "selected" ? onDrop : undefined}
      >
        <h2>{titles[col] ?? col} {#if view}<span class="count">{items.length}</span>{/if}</h2>
        {#if !view}
          {#each { length: col === "backlog" ? 4 : 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
        {:else if col === "backlog"}
          {@const first = items.filter((it) => it.bead.needs)}
          {#each first as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {@const parked = orderParked(items.filter((it) => !it.bead.needs && it.bead.owner === "parked"))}
          {#each byEpic(items.filter((it) => !it.bead.needs && it.bead.owner !== "parked")) as g (g.key)}
            {@const shut = folded.includes(g.key)}
            <div class="group">
              <div class="fold">
                <button class="quiet name" aria-expanded={!shut} title={g.title} onclick={() => fold(g.key)}>
                  <span class="chev" class:shut>▾</span><span class="trunc">{g.title}</span>
                  <span class="count">{g.items.length}</span>
                </button>
                {#if g.epic}
                  {@const e = { repo: g.repo ?? "", id: g.epic }}
                  <button class="quiet" aria-label="Open the epic {g.title}" onclick={() => (opened = e)}>Open</button>
                {/if}
              </div>
              {#if !shut}
                {#each g.items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
              {/if}
            </div>
          {/each}
          {#if parked.ordered.length}
            {@const n = parked.stale.length}
            <div class="group">
              <div class="fold">
                <button class="quiet name" aria-expanded={parkedOpen} onclick={toggleParked}>
                  <span class="chev" class:shut={!parkedOpen}>▾</span><span class="trunc">Parked</span>
                  <span class="count">{parked.ordered.length}</span>
                </button>
              </div>
              {#if parkedOpen}
                {#if n}
                  <div class="stale">
                    {#if droppingStale}
                      <p>Close {n} parked {n === 1 ? "bead" : "beads"} untouched for 2 weeks? Reopen one in bd to bring it back.</p>
                      <div class="actions">
                        <button class="warn" disabled={busyStale} onclick={() => dropStale(parked.stale)}>{busyStale ? "Sending…" : `Drop ${n}`}</button>
                        <button class="quiet" disabled={busyStale} onclick={() => (droppingStale = false)}>Keep them</button>
                      </div>
                    {:else}
                      <button class="quiet" onclick={() => (droppingStale = true)}>Drop {n} untouched for 2 weeks</button>
                    {/if}
                  </div>
                {/if}
                {#each parked.ordered as it (it.repo + it.bead.id)}{@render card(it)}{/each}
              {/if}
            </div>
          {/if}
          {#if !items.length}<p class="hint">Nothing filed. Plan work with <code>factory plan</code>.</p>{/if}
        {:else if col === "done"}
          {#each latest(items) as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if items.length > doneShown}
            <button class="quiet more" onclick={() => (allDone = !allDone)}>
              {allDone ? `Show the latest ${doneShown}` : `Show all ${items.length}`}
            </button>
          {/if}
        {:else}
          {#each items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !items.length}
            <p class="hint" class:drop={col === "selected"}>
              {col === "selected" ? "Drag a ready bead here" : "Nothing being built"}
            </p>
          {/if}
        {/if}
      </section>
    {/each}
  </main>
  {#if opened}
    {@const o = opened}
    {#key o.repo + "/" + o.id}
      <Panel
        repo={o.repo}
        id={o.id}
        {version}
        onopen={(id) => (opened = { repo: o.repo, id })}
        onclose={() => (opened = null)}
        onselect={(d) => selectBead(o.repo, d)}
        onsaid={async (text, bad) => {
          say(text, bad);
          await load();
        }}
      />
    {/key}
  {/if}
{/if}
