<script lang="ts">
  import type { RepoBeads } from "./api";
  import Button from "./Button.svelte";
  import Icon from "./Icon.svelte";
  import { cost, dollars, tokens } from "./usage";

  let { repos }: { repos: RepoBeads[] } = $props();
  let period = $state<"week" | "all">("week");
  const groups = { stages: "Stage", models: "Model", days: "Day" } as const;
  let by = $state<keyof typeof groups>("stages");
  const count = (n = 0, unit = "") => n.toLocaleString() + (unit ? " " + unit + (n === 1 ? "" : "s") : "");
</script>

<div class="report">
  <div class="report-title">
    <h2><Icon name="usage" size={22} />Usage</h2>
    <div class="switch" role="group" aria-label="Usage period">
      <Button aria-pressed={period === "week"} onclick={() => period = "week"}>Last 7 days</Button>
      <Button aria-pressed={period === "all"} onclick={() => period = "all"}>All time</Button>
    </div>
  </div>
  <div class="controls">
    <p>API equivalent combines CLI costs and estimates (≈). A + marks partial totals. Subscription bills may differ.</p>
    <div class="switch" role="group" aria-label="Group usage by">
      {#each Object.entries(groups) as [key, label]}
        <Button aria-pressed={by === key} onclick={() => by = key as keyof typeof groups}>{label}</Button>
      {/each}
    </div>
  </div>
  {#each repos as repo (repo.name)}
    {@const data = repo.usage?.[period]}
    <section>
      <h3><Icon name="repo"/>{repo.name}</h3>
      {#if !data}
        <p>{repo.read ? "Usage unavailable." : "Loading usage…"}</p>
      {:else}
        {@const u = data.total}
        {@const o = data.outcomes}
        <dl>
          <div><dt>API equivalent</dt><dd>{u.runs ? cost(u) : "—"}</dd></div>
          <div><dt>Tokens</dt><dd>{u.runs === u.missing ? "—" : count(tokens(u)) + (u.missing ? "+" : "")}</dd></div>
          <div><dt>Known cost on changes</dt><dd>{u.usd ? (100 * u.reworkUSD / u.usd).toFixed(1) + "%" : "—"}</dd></div>
          <div><dt>Merged</dt><dd>{o.merged}</dd></div>
          <div><dt>Cost per merge</dt><dd>{o.merged && u.usd ? cost({...u, usd: u.usd / o.merged}) : "—"}</dd></div>
          <div><dt>First review passed</dt><dd>{o.reviewed ? o.accepted + " / " + o.reviewed : "—"}</dd></div>
        </dl>
        <p>{count(o.escalated, "escalation")} · {count(o.escapes, "escaped bug")} · {count(u.changes, "change run")}</p>
        {#if data.checks?.length}
          <details>
            <summary>Improvement checks ({data.checks.length})</summary>
            {#each data.checks as check}<p>{check}</p>{/each}
          </details>
        {/if}
        {#if u.runs}
          <div class="scroll">
            <table aria-label={repo.name + " usage by " + groups[by].toLowerCase()}>
              <thead>
                <tr><th scope="col">{groups[by]}</th><th scope="col">API USD</th><th scope="col">Runs</th>
                  <th scope="col">Input</th><th scope="col">Output</th><th scope="col">Cache read</th><th scope="col">Cache write</th>
                </tr>
              </thead>
              <tbody>
                {#each data[by] as row (row.label)}
                  <tr>
                    <th scope="row">{row.label}</th>
                    <td>{cost(row)}<span class="bar" style:width={u.usd ? (row.usd / u.usd * 100) + "%" : "0"}></span></td>
                    <td>{row.runs}</td>
                    {#each [row.input, row.output, row.cache_read, row.cache_write] as n}
                      <td>{row.missing === row.runs ? "—" : count(n)}</td>
                    {/each}
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
          <p>{u.runs - u.unknown} of {count(u.runs, "run")} fully priced · {u.missing} missing usage · {u.inferred} with inferred models
            · {dollars(u.estimated)} estimated within total</p>
          {#if by === "models"}<p>Runs using multiple models appear under each model they used.</p>{/if}
        {:else}
          <p>No completed runs in this period.</p>
        {/if}
      {/if}
    </section>
  {/each}
</div>

<style>
  .controls, h3 { display: flex; align-items: center; flex-wrap: wrap; gap: var(--space-4); }
  p, dt, thead { margin: 0; font-size: var(--text-s); color: var(--muted); }
  section { min-width: 0; display: grid; grid-template-columns: minmax(0,1fr); gap: var(--space-6); padding: var(--space-8); border-radius: var(--radius-l); border: 1px solid var(--line); background: var(--panel); font-variant-numeric: tabular-nums; }
  h3 { font-size: var(--text-l); margin: 0; overflow-wrap: anywhere; }
  dl { display: grid; grid-template-columns: repeat(auto-fit,minmax(140px,1fr)); gap: var(--space-6); margin: 0; }
  dd { margin: 0; color: var(--ink); font-size: var(--text-title); font-weight: 600; }
  dl div:first-child dd { color: var(--accent); }
  .scroll { overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; white-space: nowrap; font-size: var(--text-s); }
  th, td { padding: var(--space-5); text-align: right; border-bottom: 1px solid var(--subtle); }
  th { font-weight: 550; }
  th:first-child { text-align: left; padding-left: 0; }
  td:nth-child(2) { position: relative; font-weight: 600; color: var(--accent); }
  .bar { position: absolute; bottom: 0; right: 0; height: 2px; background: var(--accent); }
  @container (max-width: 600px) {
    section { padding: var(--space-6); }
    dl { grid-template-columns: repeat(2, minmax(0,1fr)); }
    dd { font-size: var(--text-l); overflow-wrap: anywhere; }
    .controls .switch { margin-inline-start: 0; }
  }
</style>
