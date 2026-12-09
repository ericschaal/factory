<script lang="ts">
  import { answer, approve, drop, later, queue, type Bead, type Result } from "./api";
  import { cardAct } from "./card";
  import { markdown } from "./markdown";
  import type { Act } from "./pending";

  let {
    bead,
    repo,
    moving,
    onact,
    onopen,
  }: {
    bead: Bead;
    repo: string;
    // A move on it is out or answered: the card shows the mark instead.
    moving: boolean;
    // Makes the move and marks the card while it goes.
    onact: (what: Act, call: () => Promise<Result>) => void;
    onopen: () => void;
  } = $props();

  const act = $derived(cardAct(bead));
  const seen = $derived(bead.seen ?? "");
  // The option picked for a question, the recommended one until the lead
  // picks another for that same question.
  let picked = $state<{ id: string; letter: string } | null>(null);
  let denying = $state(false);
</script>

{#if act.kind !== "none" && !moving}
  <div class="card-act" role="group" aria-label="Act on {bead.title}">
    {#if act.kind === "answer"}
      {@const q = act.question}
      {@const pick = picked?.id === q.id ? picked.letter : q.pick}
      <p class="ask">{@html markdown(q.ask, true)}</p>
      <fieldset>
        <legend class="sr">Your answer</legend>
        {#each q.options as o (o.letter)}
          <label class="option" class:on={pick === o.letter}>
            <input type="radio" name="card-{repo}-{bead.id}" checked={pick === o.letter} onchange={() => (picked = { id: q.id, letter: o.letter })} />
            <span class="choice">{@html markdown(o.choice, true)}</span>
            {#if o.letter === q.pick}<span class="rec">Recommended</span>{/if}
          </label>
        {/each}
      </fieldset>
      <div class="actions">
        <button onclick={() => onact("send", () => answer(repo, bead.id, q.id, pick))}>Send</button>
        <button class="quiet" onclick={onopen}>Something else…</button>
      </div>
    {:else if act.kind === "approve"}
      {#if denying}
        <p>Deny drops “{bead.title}” and stops all work on it.</p>
        <div class="actions">
          <button class="warn" onclick={() => ((denying = false), onact("deny", () => drop(repo, bead)))}>Deny</button>
          <button class="quiet" onclick={() => (denying = false)}>Keep it</button>
        </div>
      {:else}
        <p>Approving lets it:</p>
        <ul class="risks">
          {#each act.risks as r (r)}<li>{r}</li>{/each}
        </ul>
        <div class="actions">
          <button onclick={() => onact("approve", () => approve(repo, bead.id, seen))}>Approve</button>
          <button class="quiet" onclick={() => (denying = true)}>Deny</button>
        </div>
      {/if}
    {:else if act.kind === "queue"}
      <div class="actions">
        <button onclick={() => onact("queue", () => queue(repo, bead.id, seen))}>Queue it</button>
        {#if act.later}<button class="quiet" onclick={() => onact("later", () => later(repo, bead.id, seen))}>Not now</button>{/if}
      </div>
    {:else}
      <div class="actions"><button class="secondary" onclick={onopen}>{act.label}</button></div>
    {/if}
  </div>
{/if}
