<script lang="ts">
  import Button from "./Button.svelte";
  import Confirm from "./Confirm.svelte";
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
    onact: (what: Act, call: () => Promise<Result>) => Promise<string>;
    onopen: () => void;
  } = $props();

  const act = $derived(cardAct(bead));
  const seen = $derived(bead.seen ?? "");
  // The option picked for a question, the recommended one until the lead
  // picks another for that same question.
  let picked = $state<{ id: string; letter: string } | null>(null);
  let denying = $state(false);
  let denyButton = $state<HTMLButtonElement>();
  let denyError = $state("");
  let pending = $state<Act | null>(null);

  async function move(what: Act, call: () => Promise<Result>) {
    pending = what;
    try {
      const error = await onact(what, call);
      if (what === "deny") {
        denyError = error;
        if (!error) denying = false;
      }
    } finally {
      pending = null;
    }
  }
</script>

{#if act.kind !== "none" && (!moving || pending !== null)}
  <div class="card-act" role="group" aria-label="Act on {bead.title}">
    {#if act.kind === "answer"}
      {@const q = act.question}
      {@const pick = picked?.id === q.id ? picked.letter : q.pick}
      <p class="ask">{@html markdown(q.ask, true)}</p>
      <fieldset disabled={pending !== null}>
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
        <Button loading={pending === "send"} disabled={pending !== null} onclick={() => move("send", () => answer(repo, bead.id, q.id, pick))}>Send</Button>
        <Button variant="quiet" disabled={pending !== null} onclick={onopen}>Something else…</Button>
      </div>
    {:else if act.kind === "approve"}
      {#if denying}
        <Confirm
          message={`This drops “${bead.title}” and stops all work on it.`}
          label="Deny"
          loading={pending === "deny"}
          error={denyError}
          onconfirm={() => { denyError = ""; void move("deny", () => drop(repo, bead)); }}
          oncancel={() => (denying = false)}
          opener={() => denyButton}
        />
      {:else}
        <p>Approving lets it:</p>
        <ul class="risks">
          {#each act.risks as r (r)}<li>{r}</li>{/each}
        </ul>
        <div class="actions">
          <Button loading={pending === "approve"} disabled={pending !== null} onclick={() => move("approve", () => approve(repo, bead.id, seen))}>Approve</Button>
          <Button variant="quiet" bind:element={denyButton} disabled={pending !== null} onclick={() => { denyError = ""; denying = true; }}>Deny</Button>
        </div>
      {/if}
    {:else if act.kind === "queue"}
      <div class="actions">
        <Button loading={pending === "queue"} disabled={pending !== null} onclick={() => move("queue", () => queue(repo, bead.id, seen))}>Queue it</Button>
        {#if act.later}<Button variant="quiet" loading={pending === "later"} disabled={pending !== null} onclick={() => move("later", () => later(repo, bead.id, seen))}>Not now</Button>{/if}
      </div>
    {:else}
      <div class="actions"><Button variant="secondary" disabled={pending !== null} onclick={onopen}>{act.label}</Button></div>
    {/if}
  </div>
{/if}
