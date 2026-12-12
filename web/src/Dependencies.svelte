<script lang="ts">
  import Icon from "./Icon.svelte";
  import GraphViewport from "./GraphViewport.svelte";
  import SourceTag from "./SourceTag.svelte";
  import { prLabel } from "./card";
  import { diagram, nodeHeight, nodeWidth, workStatus, type Dependency, type Group } from "./dependencies";
  import type { MergeLineData } from "./mergeline";
  import { markKey } from "./pending";
  import { matches } from "./search";

  let { repo, nodes, groups, waiting, merges, list, search, opened, onopen }: {
    repo: string;
    nodes: Map<string, Dependency>;
    groups: Group[];
    waiting: number;
    merges?: MergeLineData;
    list: boolean;
    search: string;
    opened?: string;
    onopen: (id: string) => void;
  } = $props();

  let hovered = $state<string>();
  let focused = $state<string>();
  const active = $derived(hovered ?? focused ?? opened);
  const layouts = $derived(groups.map((group) => ({ group, layout: diagram(group) })));
  const decisions = $derived(groups.flatMap((g) => g.nodes.filter((n) => n.bead?.needs && n.unlocks.size)));
  const hit = (n: Dependency) => !!search.trim() && matches(n.bead ?? n, search);
  const status = (n: Dependency) => workStatus(n.bead, merges?.byID.get(n.id));
  const pull = (n: Dependency) => n.bead?.pr ? prLabel(n.bead.pr) : undefined;
  const names = (ids: Set<string>) => [...ids].map((id) => nodes.get(id)!.title).join(", ");
  function description(n: Dependency) {
    return [
      n.title, n.id, pull(n), status(n).text,
      n.waits.size ? `Waits on ${names(n.waits)}` : "",
      n.unlocks.size ? `Unlocks ${names(n.unlocks)}` : "",
    ].filter(Boolean).join(". ");
  }
</script>

{#snippet connector(path: string, arrow: string, lit = false)}
  <g class:lit>
    <path d={path} vector-effect="non-scaling-stroke" fill="none" stroke="currentColor" />
    <path d={arrow} fill="currentColor" />
  </g>
{/snippet}

{#snippet state(n: Dependency)}
  {@const s = status(n)}
  <span class="state {s.tone}">
    <Icon name={s.tone === "attention" ? "alarm" : s.tone === "active" ? "building" : s.tone === "waiting" ? "later" : "queued"} size={14} />
    <span class="trunc">{s.text}</span>
  </span>
{/snippet}

{#snippet link(n: Dependency)}
  <button type="button" class="link" class:hit={hit(n)} data-key={markKey(repo, n.id)}
    aria-expanded={opened === n.id} onclick={() => onopen(n.id)}>
    <span class="link-title">{n.title}{#if pull(n)}<span class="pr">{pull(n)}</span>{/if}</span>
    <span class="link-meta">{@render state(n)}<SourceTag bead={n.bead} /></span>
    <Icon name="right" />
  </button>
{/snippet}

<section class="dependencies" aria-label="Dependencies in {repo}">
  <header>
    <h3><Icon name="repo" size={18} />{repo}</h3>
    <span>{waiting} waiting</span>
    {#if decisions.length}
      <button class="decision" type="button" onclick={() => onopen(decisions[0].id)}
        title={decisions.map((n) => n.title).join(", ")}>
        <Icon name="alarm" size={15} />{decisions.length} {decisions.length === 1 ? "blocker needs" : "blockers need"} you<Icon name="right" size={14} />
      </button>
    {/if}
  </header>
  {#each layouts as { group, layout }, i (group.nodes[0].id)}
    {#if layout && !list}
      <GraphViewport label="Dependency group {i + 1} in {repo}" width={layout.width} {opened} {search}>
        <svg width="100%" height={layout.height} viewBox="0 0 {layout.width} {layout.height}" preserveAspectRatio="none" aria-hidden="true">
          {#each layout.edges as edge}{@render connector(edge.path, edge.arrow)}{/each}
          {#if active}
            {#each layout.edges.filter((e) => e.from === active || e.to === active) as edge}
              {@render connector(edge.path, edge.arrow, true)}
            {/each}
          {/if}
        </svg>
        {#each layout.points as { node, x, y } (node.id)}
          <button type="button" class="node" data-key={markKey(repo, node.id)}
            style:left="{100 * x / layout.width}%" style:top="{y}px"
            style:width="{100 * nodeWidth / layout.width}%" style:height="{nodeHeight}px"
            class:hit={hit(node)}
            class:lit={active && (node.waits.has(active) || node.unlocks.has(active))}
            aria-expanded={opened === node.id} title={description(node)}
            onmouseenter={() => hovered = node.id} onmouseleave={() => hovered = undefined}
            onfocus={() => focused = node.id} onblur={() => focused = undefined}
            onclick={() => onopen(node.id)}>
            <span class="top">
              {@render state(node)}
              {#if pull(node)}
                <span class="pr"><Icon name="pr" size={13} />{pull(node)}</span>
              {:else}
                <code class="trunc"><bdi>{node.id}</bdi></code>
              {/if}
            </span>
            <span class="title">{node.title}</span>
            <span class="bottom">
              <span class="counts">
                {#if node.waits.size}<span>Waits on {node.waits.size}<span class="sr">, {names(node.waits)}</span></span>{/if}
                {#if node.unlocks.size}<span>Unlocks {node.unlocks.size}<span class="sr">, {names(node.unlocks)}</span></span>{/if}
              </span>
              <SourceTag bead={node.bead} />
              {#if pull(node)}<span class="sr">{node.id}</span>{/if}
              <Icon name="right" size={14} />
            </span>
          </button>
        {/each}
      </GraphViewport>
    {:else}
      <div class="list">
        {#if !layout}
          <p class="cycle"><Icon name="alarm" />Circular dependency. These cards can’t be put in order.</p>
        {/if}
        {#each group.nodes.filter((n) => n.waits.size) as n (n.id)}
          <div class="pair">
            <div class="waiting-card">{@render link(n)}</div>
            <span class="label">Waits on</span>
            <div class="before">
              {#each n.waits as id (id)}{@render link(nodes.get(id)!)}{/each}
            </div>
          </div>
        {/each}
      </div>
    {/if}
  {/each}
</section>

<style>
  .dependencies { overflow-wrap: anywhere; min-width: 0; background: var(--panel); border: 1px solid var(--line); border-radius: var(--radius-l); box-shadow: var(--shadow-card); }
  header, h3 { display: flex; align-items: center; gap: var(--space-4); }
  header { padding: var(--space-6) var(--space-8); gap: var(--space-6); flex-wrap: wrap; font-size: var(--text-s); color: var(--muted); }
  h3 { margin: 0; font-size: var(--text-l); color: var(--ink); font-weight: 650; }
  h3 :global(svg) { color: var(--muted); }
  svg { display: block; color: var(--muted); }
  g { stroke-width: 1.5; }
  g.lit { color: var(--accent); stroke-width: 2.5; }
  button { font: inherit; color: var(--ink); text-align: start; cursor: pointer; background: var(--panel); }
  .node { position: absolute; border: 1px solid var(--line); border-radius: var(--radius-l); box-shadow: var(--shadow-card); display: flex; flex-direction: column; padding: var(--space-5) var(--space-6); gap: var(--space-2); }
  .node.lit { border-color: var(--accent); }
  .node.hit, .link.hit { background: var(--tint); }
  .node:hover, .node:focus, .node[aria-expanded=true] { border-color: var(--accent); background: var(--tint); }
  .node[aria-expanded=true] { outline: 1px solid var(--accent); }
  .top, .bottom { display: flex; align-items: center; gap: var(--space-4); font-size: var(--text-xs); color: var(--muted); }
  .bottom { margin-top: auto; }
  .counts { display: flex; flex-wrap: wrap; column-gap: var(--space-5); line-height: 1.35; margin-inline-end: auto; }
  .bottom :global(.source-tag) { flex: none; max-width: 42%; box-sizing: border-box; overflow: hidden; text-overflow: ellipsis; }
  .top { justify-content: space-between; }
  .pr { display: inline-flex; gap: var(--space-2); align-items: center; font-size: var(--text-xs); font-weight: 550; color: var(--soft); }
  .decision { display: flex; align-items: center; gap: var(--space-2); color: var(--alarm); font-size: var(--text-s); font-weight: 550; border: 0; border-radius: var(--radius-m); padding: var(--space-2) var(--space-4); margin-inline-start: auto; background: color-mix(in srgb, currentColor 7%, var(--panel)); }
  .decision:hover { background: color-mix(in srgb, currentColor 12%, var(--panel)); }
  .top code { font-size: var(--text-xs); max-width: 40%; flex-shrink: 100; direction: rtl; }
  .top .pr { flex: none; }
  .state { display: inline-flex; gap: var(--space-2); align-items: center; font-weight: 550; min-width: 0; color: var(--muted); font-size: var(--text-xs); }
  .attention { color: var(--alarm); }
  .waiting { color: var(--ask); }
  .waiting-card .state :global(.trunc), .before .state :global(.trunc) { white-space: normal; }
  .active { color: var(--accent); }
  .title { font-weight: 600; line-height: 1.4; letter-spacing: -0.01em; display: -webkit-box; -webkit-line-clamp: 2; line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; overflow-wrap: anywhere; }
  .pair { display: grid; align-items: start; grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr); gap: var(--space-5); padding: var(--space-5); border-top: 1px solid var(--subtle); }
  .label { display: flex; align-items: center; color: var(--muted); font-size: var(--text-s); gap: var(--space-3); padding-top: var(--space-5); }
  .link { width: 100%; padding: var(--space-4) var(--space-5); border: none; border-radius: var(--radius-m); display: grid; align-items: center; grid-template-columns: minmax(0, 1fr) auto; gap: var(--space-2) var(--space-6); font-weight: 550; overflow-wrap: anywhere; }
  .link :global(> svg) { grid-row: 1 / 3; grid-column: 2; color: var(--muted); }
  .link-title { display: flex; flex-wrap: wrap; align-items: baseline; gap: var(--space-1) var(--space-3); }
  .link-meta { display: flex; flex-wrap: wrap; align-items: center; gap: var(--space-1) var(--space-4); }
  .link:hover, .link:focus, .link[aria-expanded=true] { background: var(--tint); color: var(--accent); }
  .cycle { display: flex; gap: var(--space-4); align-items: center; margin: 0; padding: var(--space-6) var(--space-8); color: var(--alarm); border-top: 1px solid var(--line); }
  @container (max-width: 650px) {
    header { padding-inline: var(--space-6); }
    .pair { grid-template-columns: minmax(0, 1fr); padding: var(--space-4); gap: var(--space-2); }
    .label { padding: 0 var(--space-5); font-size: var(--text-xs); }
    .before { border-left: 2px solid var(--line); padding-left: var(--space-2); margin: 0 0 var(--space-2) var(--space-5); }
  }
</style>
