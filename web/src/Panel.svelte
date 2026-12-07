<script lang="ts">
  import { answer, bead, type Detail, type Ref } from "./api";

  let {
    repo,
    id,
    version,
    onopen,
    onclose,
    onselect,
    ondrop,
    onsaid,
  }: {
    repo: string;
    id: string;
    // Changes whenever the board does, so the panel reads the bead again.
    version: number;
    onopen: (id: string) => void;
    onclose: () => void;
    onselect: (d: Detail) => void;
    ondrop: (d: Detail) => void;
    onsaid: (text: string, bad: boolean) => void;
  } = $props();

  let d = $state<Detail | null>(null);
  let failed = $state("");
  let words = $state("");
  let sending = $state(false);

  $effect(() => {
    const [r, i] = [repo, id];
    void version;
    bead(r, i).then(
      (x) => {
        if (r === repo && i === id) {
          d = x;
          failed = "";
        }
      },
      (e) => (failed = String(e)),
    );
  });

  // A new bead starts with an empty box.
  $effect(() => {
    void id;
    words = "";
  });

  async function send(choice: string, text = "") {
    if (!d) return;
    sending = true;
    const res = await answer(repo, d.id, d.question?.id ?? "", choice, text);
    sending = false;
    onsaid(res.message ?? res.error ?? "", !!res.error);
    if (!res.error) words = "";
  }

  const droppable = $derived(d && d.column !== "done" && !d.dropping);
  const when = (t: string) => new Date(t).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
</script>

<svelte:window onkeydown={(e) => e.key === "Escape" && onclose()} />

{#snippet refs(label: string, list: Ref[])}
  <div class="refs">
    <span class="label">{label}</span>
    {#each list as r (r.id)}
      <button class="ref" onclick={() => onopen(r.id)}>{r.id}{r.title ? ` · ${r.title}` : ""}</button>
    {/each}
  </div>
{/snippet}

<aside class="panel" aria-label="Bead {id}">
  <div class="top">
    <span class="meta">
      {repo} · {id}{#if d} · {d.type} · P{d.priority}{d.size ? ` · size ${d.size}` : ""}{/if}
    </span>
    <button class="link" onclick={onclose} aria-label="Close">Close</button>
  </div>
  {#if failed}
    <p class="bad">{failed}</p>
  {:else if !d}
    <p class="muted">Reading {id}…</p>
  {:else}
    <h2 class="name">{d.title}</h2>

    {#if d.waiting}
      <section class="ask">
        {#if d.question}
          <p class="flag">{d.question.ask}</p>
          <p>{d.question.proposal}</p>
          <div class="options">
            {#each d.question.options as o (o.letter)}
              <button class="option" class:pick={o.letter === d.question.pick} disabled={sending} onclick={() => send(o.letter)}>
                <b>{o.letter} · {o.choice}</b>{#if o.letter === d.question.pick}<span class="rec"> recommended</span>{/if}
                <span class="muted">{o.consequence}{o.waits ? " It keeps waiting for you." : ""}</span>
              </button>
            {/each}
          </div>
          <p class="muted">Recommended because {d.question.why}</p>
        {:else}
          <p class="flag">It waits for your answer.</p>
        {/if}
        <textarea bind:value={words} rows="3" placeholder={d.question ? "Or say what to do instead" : "Say what to do"}></textarea>
        <button disabled={sending || !words.trim()} onclick={() => send("", words)}>Send</button>
      </section>
    {/if}

    {#if d.risks?.length}
      <ul class="risks" aria-label="Risks selecting it allows">
        {#each d.risks as r (r)}<li>It {r}</li>{/each}
      </ul>
    {/if}
    {#if d.dropping}<p class="flag">Being dropped</p>{/if}
    {#if d.holder}<p class="muted">Held by {d.holder}</p>{/if}
    {#if d.notWhy}<p class="muted">Can't select: {d.notWhy}</p>{/if}

    {#if d.selectable || droppable}
      <div class="actions">
        {#if d.selectable}<button onclick={() => d && onselect(d)}>Select</button>{/if}
        {#if droppable}<button class="link" onclick={() => d && ondrop(d)}>Drop</button>{/if}
      </div>
    {/if}

    {#if d.pr}<p><a href={d.pr} target="_blank" rel="noreferrer">{d.pr.replace(/^https:\/\/github\.com\//, "")}</a></p>{/if}
    {#if d.parent}{@render refs("Epic", [d.parent])}{/if}
    {#if d.deps?.length}{@render refs("After", d.deps)}{/if}
    {#if d.children?.length}{@render refs("Beads", d.children)}{/if}

    {#if d.description}<h3>Description</h3><div class="text">{d.description}</div>{/if}
    {#if d.acceptance}<h3>Acceptance</h3><div class="text">{d.acceptance}</div>{/if}
    {#if d.design}<h3>Design</h3><div class="text">{d.design}</div>{/if}

    {#if d.history?.length}
      <h3>History</h3>
      <ol class="history">
        {#each d.history as e, i (i)}
          <li>
            <span class="muted">{when(e.time)} · {e.what === "comment" ? e.who || "comment" : e.what}</span>
            {#if e.detail}<div class="text">{e.detail}</div>{/if}
            {#if e.link}<a href={e.link} target="_blank" rel="noreferrer">{e.link}</a>{/if}
          </li>
        {/each}
      </ol>
    {/if}
  {/if}
</aside>
