<script lang="ts">
  import { onMount } from "svelte";
  import { board, drop, key, select, type Bead, type View } from "./api";
  import BeadCard from "./BeadCard.svelte";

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

  async function load() {
    try {
      view = await board();
      failed = "";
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

  function say(text: string, bad = false) {
    note = { text, bad };
  }

  async function doSelect(r: string, b: Bead) {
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
  <main>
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
        {#each items as { repo: r, bead } (r + bead.id)}
          <BeadCard
            {bead}
            repo={many ? r : ""}
            ondragstart={() => (dragging = { repo: r, bead })}
            ondragend={() => {
              dragging = null;
              over = false;
            }}
            onselect={() => doSelect(r, bead)}
            ondrop={() => doDrop(r, bead)}
          />
        {/each}
      </section>
    {/each}
  </main>
{/if}
