# Agent containers

Implement, review and refinement runs work in throwaway Docker containers,
so an agent may do anything inside one (sudo, ports, temp files, the open
web) while the host, the local network and the lead's credentials stay out
of its reach. The factory drives the `docker` CLI only ([internal/container](../internal/container)).

## Decisions

- **No credentials enter a run.** No git credentials, GitHub token or SSH
  agent: a run clones the host's bare mirror, and the host pushes its
  result with its own credentials.
- **The container is the boundary, so the agent has no rules.** Claude
  Code, agy and Codex run with every permission and no allow or deny lists.
  The model's sign-in is the one secret that enters, each from a docker
  volume (Claude's long-lived token mounted read-only, since it never
  refreshes; agy's and Codex's as a copy), and the agent's
  session state lives in the run volume so a later run resumes it
  ([internal/agent/container.go](../internal/agent/container.go)). Confined
  runs, whose allowed commands use the lead's credentials, stay on the host.
- **Codex's sign-in comes back out.** Codex rotates the refresh token of a
  ChatGPT sign-in and a superseded copy stops working, so the volume has a
  sign-in of its own, not a copy of the host's, and a run that refreshed it
  writes it back ([`CodexSaveArgs`](../internal/container/auth.go)); the
  later refresh of two always wins. Two runs that refresh at once leave one
  failing to sign in, which the retry of a failed run covers.
- **One way to sign in, whatever the CLI keeps.** `factory login <provider>`
  runs that CLI's own sign-in in the repo's image and keeps the result
  where runs read it; `factory run`, `factory doctor` and
  `factory login --status` ask each CLI a repo uses whether it finds a
  sign-in, the way a run reads it
  ([`agent.SignInFor`](../internal/agent/login.go)): present, not proven,
  since claude's says yes to a revoked token.
  Ctrl-C cancels a login: the CLI runs under `--init`, and on a terminal
  Ctrl-C is docker's detach key, since a CLI drawing its own screen reads
  the key as input.
- **The live planner runs in a container too, with its tools on the host.**
  `factory plan` runs Claude Code or Codex in a container like a run's, with every
  permission inside it and every sign-in the repo's config uses, as an
  unattended planner run has
  ([`PlannerSignIns`](../internal/dispatch/owner.go)). Reading beads and
  GitHub, and filing beads, stay in an MCP server on the host: the firewall
  keeps containers off the host, so the host reaches in, joining the
  server to named pipes in the run volume, a pair for each connection, with `docker exec`
  ([`ServeDoor`](../internal/dispatch/owner.go)): no port, no socket mount.
  Nothing the session makes carries the factory home's label, so a starting
  dispatcher's sweep leaves it alone; the next `factory plan` removes what a
  killed one left. Its transcript leaves as a stream, like a run's result.
- **A live Codex session starts no MCP server but the factory's.** The
  sign-in alone brings more: Codex starts the servers of the plugins and
  apps installed on the signed-in ChatGPT account, and those the clone's
  `.codex/config.toml` configures. The first are turned off as features
  ([`Codex.InteractiveArgs`](../internal/agent/codex_session.go)), the
  clone's by Codex's own allowlist
  ([`CodexSessionSeedArgs`](../internal/container/session.go)).
- **A run's result leaves as a stream, never as files.** A container with
  no network and the run volume read-only prints a git bundle on stdout; the
  host writes it to a file it made and fetches that as hostile input
  ([`gitx.Repo.FetchBundle`](../internal/gitx/bundle.go)). An output folder
  the run could write would let it pose a repository as the bundle and run
  code on the host through its config; a fetch with tags would plant them.
- **The dispatcher's git never runs where a run wrote.** Git in a run's
  clone runs in a container step ([`DockerWorkspace`](../internal/dispatch/docker.go));
  the host reads only the commits it fetched. The mirror is synced from the
  host repo's own fetch, so it needs no credentials either.
- **A bead keeps its workspace until it closes.** Each review and CI round
  then finds its clone set up and its session there, which saves a clone,
  a setup and a cold session per round
  ([`pipeline.LeftoverWorkspaces`](../internal/pipeline/workspace.go)).
  Reviews and refinements start clean each time. Every volume and
  container is labelled with the factory home that made it, and a
  dispatcher's sweeps touch only its own home's
  ([`pipeline.OwnWorkspaces`](../internal/pipeline/workspace.go)): one
  docker may serve several homes. The exception is what a rebuild brings
  back: at start, the dispatcher prunes docker's old build cache and
  dangling images, whoever made them
  ([`DockerWorkspace.Sweep`](../internal/dispatch/docker.go)). The workspaces of a repo that is no
  longer registered are logged at start and kept, since it may come back
  ([`pipeline.UnregisteredWorkspaces`](../internal/pipeline/workspace.go)).
- **The runtime's failures are interruptions, up to a point.** A run
  docker fails is tried again, not counted against the bead, until it has
  happened too often in a row; then the lead is asked
  ([`pipeline.InfraQuestion`](../internal/pipeline/container.go)).
- **Changes to `.github/` need the bead's say-so.** Workflows run with the
  repo's secrets, so a run whose commits touch `.github/` hands nothing
  over unless the bead is labelled `allow:github`; otherwise the lead is
  asked ([`pipeline.GuardWorkflows`](../internal/pipeline/workflows.go)).
- **There is no switch back to the host.** `factory run` refuses to start
  until `factory doctor` passes, and an unconfined run with no container
  is refused ([`placed`](../internal/agent/container.go)). Agy signs in
  only in containers, so the probe of its paused quota between runs runs
  in a workspace of its own with no clone, removed after it
  ([`probeSpec`](../internal/dispatch/workspace.go)).
- **A repo's recipe adds tools, never permissions.** Its
  `.devcontainer/devcontainer.json` names an image or a Dockerfile; the
  runtime keys are ignored ([`LoadRecipe`](../internal/container/recipe.go)).
  Repos without one use the default image ([container/Dockerfile](../container/Dockerfile)).
  A recipe is a normal Debian or Ubuntu image or Dockerfile, naming nothing
  of the factory's: the factory adds the agents and their plugin on top
  ([container/layer.Dockerfile](../container/layer.Dockerfile)), since they
  need glibc and apt-get. Runs are uid 1000 with `HOME=/home/agent`, so a
  recipe installs its tools system-wide or as uid 1000. The recipe is read
  from the base branch, never from a run's branch.
- **The firewall lives below docker.** Runs share a bridge network with no
  traffic between containers, and iptables rules on the docker host
  ([container/firewall.sh](../container/firewall.sh)) keep every container,
  `docker build` included, off private addresses and the host itself.
  `factory doctor` checks it from inside a container.

## Set up the runtime

**Mac:** a dedicated [Colima](https://github.com/abiosoft/colima) profile,
`factory`, whose VM shares only `~/.factory/mirrors`, read-only, and runs the
firewall script on every boot ([container/colima-factory.yaml](../container/colima-factory.yaml);
size its CPU, memory and disk for your run slots). `factory doctor` prints
the commands that create it.

**Linux:** plain Docker, with the firewall script run on the host at every
boot. Rootless Docker is not verified yet.

Then run `factory doctor` until it passes.
