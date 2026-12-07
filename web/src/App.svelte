<script lang="ts">
  import { onMount } from "svelte";
  import { board, drop, key, select, type Bead, type View } from "./api";
  import BeadCard from "./BeadCard.svelte";
  import Panel from "./Panel.svelte";

  const titles: Record<string, string> = {
    backlog: "Backlog",
    selected: "Selected",
    implementing: "Implementing",
    ci: "CI",
    review: "Review",
    merge: "Merge",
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
  let version = $state(0);

  async function load() {
    try {
      view = await board();
      failed = "";
      version++;
    } catch (e) {
      failed = String(e);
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

  function inColumn(col: string) {
    return shown.flatMap((r) => r.beads.filter((b) => b.column === col).map((b) => ({ repo: r.name, bead: b })));
  }

  type Item = { repo: string; bead: Bead };
  type Group = { key: string; repo?: string; epic?: string; title: string; items: Item[] };

  // The Backlog by epic: each epic with its beads, then the beads in none.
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

  const doneShown = 5;
  let allDone = $state(false);
  function latest(items: Item[]) {
    const sorted = [...items].sort((a, b) => b.bead.updated.localeCompare(a.bead.updated));
    return allDone ? sorted : sorted.slice(0, doneShown);
  }

  function say(text: string, bad = false) {
    note = { text, bad };
  }

  async function doSelect(r: string, b: Bead) {
    if (!b.selectable) return;
    if (b.risks?.length && !confirm(`Select ${b.id}?\n\nSelecting allows it:\n- ${b.risks.join("\n- ")}`)) return;
    const res = await select(r, b);
    say(res.message ?? res.error ?? "", !!res.error);
    load();
  }

  async function doDrop(r: string, b: Bead) {
    if (!confirm(`Drop ${b.id}: ${b.title}?`)) return;
    const res = await drop(r, b);
    say(res.message ?? res.error ?? "", !!res.error);
    load();
  }

  function onDrop(e: DragEvent) {
    e.preventDefault();
    over = false;
    if (dragging) doSelect(dragging.repo, dragging.bead);
    dragging = null;
  }
</script>

{#snippet card({ repo: r, bead }: Item)}
  <BeadCard
    {bead}
    repo={many ? r : ""}
    open={opened?.repo === r && opened?.id === bead.id}
    ondragstart={() => (dragging = { repo: r, bead })}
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
  <span class="live" class:on={live}>{live ? "Live" : "Reconnecting"}</span>
</header>

{#if !key}
  <p class="empty">Open the link that <code>factory board</code> printed in your terminal: it carries the board's key.</p>
{:else if failed}
  <p class="empty bad">Could not read the board: {failed}</p>
{:else if !view}
  <p class="empty">Reading the beads…</p>
{:else}
  {#each shown.filter((r) => r.error) as r (r.name)}
    <p class="bad">{r.name}: {r.error}</p>
  {/each}
  {#if note}
    <p class="note" class:bad={note.bad}>{note.text} <button class="link" onclick={() => (note = null)}>Dismiss</button></p>
  {/if}
  <main class:narrow={opened}>
    {#each view.columns as col (col)}
      {@const items = inColumn(col)}
      <section
        class="col"
        class:target={col === "selected" && dragging}
        class:over={col === "selected" && over}
        aria-label={titles[col]}
        ondragover={(e) => {
          if (col === "selected" && dragging) {
            e.preventDefault();
            over = true;
          }
        }}
        ondragleave={() => (over = false)}
        ondrop={col === "selected" ? onDrop : undefined}
      >
        <h2>{titles[col]} <span class="count">{items.length}</span></h2>
        {#if col === "backlog"}
          {#each byEpic(items) as g (g.key)}
            {@const shut = folded.includes(g.key)}
            <div class="group">
              <div class="fold">
                <button class="link" aria-expanded={!shut} onclick={() => fold(g.key)}>{shut ? "▸" : "▾"} {g.title}</button>
                <span class="count">{g.items.length}</span>
                {#if g.epic}
                  {@const e = { repo: g.repo ?? "", id: g.epic }}
                  <button class="link" aria-label="Open epic {g.title}" onclick={() => (opened = e)}>open</button>
                {/if}
              </div>
              {#if !shut}
                {#each g.items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
              {/if}
            </div>
          {/each}
        {:else if col === "done"}
          {#each latest(items) as it (it.repo + it.bead.id)}{@render card(it)}{/each}
          {#if items.length > doneShown}
            <button class="link more" onclick={() => (allDone = !allDone)}>
              {allDone ? `Show the latest ${doneShown}` : `Show all ${items.length}`}
            </button>
          {/if}
        {:else}
          {#each items as it (it.repo + it.bead.id)}{@render card(it)}{/each}
        {/if}
      </section>
    {/each}
  </main>
  {#if opened}
    {@const o = opened}
    <Panel
      repo={o.repo}
      id={o.id}
      {version}
      onopen={(id) => (opened = { repo: o.repo, id })}
      onclose={() => (opened = null)}
      onselect={(d) => doSelect(o.repo, d)}
      ondrop={(d) => doDrop(o.repo, d)}
      onsaid={(text, bad) => {
        say(text, bad);
        load();
      }}
    />
  {/if}
{/if}
