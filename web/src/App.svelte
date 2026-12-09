<script lang="ts">
  import { onMount } from "svelte";
  import { board, dropMany, key, type Bead, type View } from "./api";
  import { compareBeads, orderLater, relationOf } from "./graph";
  import BeadCard from "./BeadCard.svelte";
  import Panel from "./Panel.svelte";

  const titles: Record<string, string> = {
    "needs-you": "Needs you",
    shaping: "Shaping",
    later: "Later",
    queued: "Queued",
    building: "Building",
    done: "Done",
  };
  // What an empty column says.
  const empty: Record<string, string> = {
    "needs-you": "Nothing waits on you",
    shaping: "Nothing filed. Plan work with factory plan.",
    later: "Nothing set aside",
    queued: "Nothing queued",
    building: "Nothing being built",
  };

  let view = $state<View | null>(null);
  let failed = $state("");
  let live = $state(false);
  let repo = $state("all");
  let note = $state<{ text: string; bad: boolean } | null>(null);
  let opened = $state<{ repo: string; id: string } | null>(null);
  let hovered = $state<{ repo: string; id: string } | null>(null);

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
      failed = "";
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

  const active = $derived.by(() => {
    const ref = hovered ?? opened;
    if (!ref) return null;
    const r = shown.find((x) => x.name === ref.repo);
    const b = r?.beads.find((x) => x.id === ref.id);
    return b ? { repo: ref.repo, bead: b } : null;
  });

  function inColumn(col: string): Item[] {
    const items = shown.flatMap((r) => r.beads.filter((b) => b.column === col).map((b) => ({ repo: r.name, bead: b })));
    return items.sort((a, b) => compareBeads(a.bead, b.bead));
  }

  // Beads being shaped by epic: each epic with its beads, then the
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

  // Dropping the stale beads in Later asks once more, naming how many it closes.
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

</script>

{#snippet card({ repo: r, bead }: Item)}
  <BeadCard
    {bead}
    repo={many ? r : ""}
    open={opened?.repo === r && opened?.id === bead.id}
    relation={relationOf({ repo: r, id: bead.id }, active)}
    onhover={(on) => {
      if (on) hovered = { repo: r, id: bead.id };
      else if (hovered?.repo === r && hovered?.id === bead.id) hovered = null;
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
      <section class="col" class:you={col === "needs-you"} aria-label={titles[col]}>
        <h2>{titles[col] ?? col} {#if view}<span class="count">{items.length}</span>{/if}</h2>
        {#if !view}
          {#each { length: col === "shaping" ? 4 : 2 } as _, i (i)}<div class="bead skeleton" aria-hidden="true"></div>{/each}
        {:else if col === "shaping"}
          {@const groups = byEpic(items)}
          {#if groups.length === 1 && !groups[0].epic}
            {#each items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {:else}
          {#each groups as g (g.key)}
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
          {/if}
          {#if !items.length}<p class="hint">{empty[col]}</p>{/if}
        {:else if col === "later"}
          {@const later = orderLater(items)}
          {@const n = later.stale.length}
          {#if n}
            <div class="stale">
              {#if droppingStale}
                <p>Close {n} {n === 1 ? "bead" : "beads"} untouched for 2 weeks? Reopen one in bd to bring it back.</p>
                <div class="actions">
                  <button class="warn" disabled={busyStale} onclick={() => dropStale(later.stale)}>{busyStale ? "Sending…" : `Drop ${n}`}</button>
                  <button class="quiet" disabled={busyStale} onclick={() => (droppingStale = false)}>Keep them</button>
                </div>
              {:else}
                <button class="quiet" onclick={() => (droppingStale = true)}>Drop {n} untouched for 2 weeks</button>
              {/if}
            </div>
          {/if}
          {#each later.ordered as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !items.length}<p class="hint">{empty[col]}</p>{/if}
        {:else if col === "done"}
          {#each latest(items) as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if items.length > doneShown}
            <button class="quiet more" onclick={() => (allDone = !allDone)}>
              {allDone ? `Show the latest ${doneShown}` : `Show all ${items.length}`}
            </button>
          {/if}
        {:else}
          {#each items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if !items.length}<p class="hint">{empty[col]}</p>{/if}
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
        onBoard={view?.repos.find((r) => r.name === o.repo)?.beads.find((b) => b.id === o.id)}
        onopen={(id) => (opened = { repo: o.repo, id })}
        onclose={() => (opened = null)}
        onsaid={async (text, bad) => {
          say(text, bad);
          await load();
        }}
      />
    {/key}
  {/if}
{/if}
