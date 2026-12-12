<script lang="ts">
  import Button from "./Button.svelte";
  import Choices from "./Choices.svelte";
  import Confirm from "./Confirm.svelte";
  import Icon from "./Icon.svelte";
  import { answer, approve, drop, later, queue, replan, type Bead, type Result } from "./api";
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
    onopen: (compose?: boolean) => void;
  } = $props();

  const act = $derived(cardAct(bead));
  const seen = $derived(bead.seen ?? "");
  // The option picked for a question, the recommended one until the lead
  // picks another for that same question.
  let picked = $state<{ key: string; letter: string } | null>(null);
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
  <div class="card-act" class:quick={act.kind === "open" || act.kind === "queue"} role="group" aria-label="Act on {bead.title}">
    {#if act.kind === "answer" || act.kind === "replan"}
      {@const q = act.question}
      {@const questionKey = act.kind === "answer" ? `answer:${act.question.id}` : `replan:${seen}:${JSON.stringify(q)}`}
      {@const pick = picked?.key === questionKey ? picked.letter : q.pick}
      <Choices options={q.options} legend={q.ask} pick={q.pick} bind:value={() => pick, (v) => (picked = { key: questionKey, letter: v ?? q.pick })} name="card-{repo}-{bead.id}" compact disabled={pending !== null} />
      <div class="actions">
        <Button loading={pending === "send"} disabled={pending !== null} onclick={() => move("send", () => act.kind === "answer"
          ? answer(repo, bead.id, act.question.id, pick)
          : replan(repo, { id: bead.id, hash: seen }, [{ choice: pick, text: "" }], ""))}><Icon name="send" />Send answer</Button>
        <Button variant="quiet" disabled={pending !== null} onclick={() => onopen(true)}>Something else…</Button>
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
        <p>What you’re approving</p>
        <ul class="risks">
          {#each act.risks as r (r)}<li>{r}</li>{/each}
        </ul>
        <div class="actions">
          <Button loading={pending === "approve"} disabled={pending !== null} onclick={() => move("approve", () => approve(repo, bead.id, seen))}><Icon name="check" />Approve</Button>
          <Button variant="quiet" bind:element={denyButton} disabled={pending !== null} onclick={() => { denyError = ""; denying = true; }}>Deny</Button>
        </div>
      {/if}
    {:else if act.kind === "queue"}
      <div class="actions">
        <Button loading={pending === "queue"} disabled={pending !== null} onclick={() => move("queue", () => queue(repo, bead.id, seen))}>Queue it</Button>
        {#if act.later}<Button variant="quiet" loading={pending === "later"} disabled={pending !== null} onclick={() => move("later", () => later(repo, bead.id, seen))}>Not now</Button>{/if}
      </div>
    {:else}
      <div class="actions"><Button variant="secondary" disabled={pending !== null} onclick={() => onopen()}>{act.label}<Icon name="right" /></Button></div>
    {/if}
  </div>
{/if}
