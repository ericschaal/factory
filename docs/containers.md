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
  Code and agy run with every permission and no allow or deny lists. The
  model's sign-in is the one secret that enters (Claude's by env file,
  agy's as a copy of a signed-in volume), and the agent's session state
  lives in the run volume so a later run resumes it
  ([internal/agent/container.go](../internal/agent/container.go)). Confined
  runs, whose allowed commands use the lead's credentials, stay on the host.
- **A run's result leaves as a stream, never as files.** A container with
  no network and the run volume read-only prints a git bundle on stdout; the
  host writes it to a file it made and fetches that as hostile input
  ([`gitx.Repo.FetchBundle`](../internal/gitx/bundle.go)). An output folder
  the run could write would let it pose a repository as the bundle and run
  code on the host through its config; a fetch with tags would plant them.
- **The dispatcher's git never runs where a run wrote.** A run works in a
  workspace, a docker volume its steps clone into and bundle from, each in
  a container ([`DockerWorkspace`](../internal/dispatch/docker.go)); what
  the host reads of a run's work it reads from the fetched commit. A
  repo's mirror, `~/.factory/mirrors/<repo>`, is synced from the host
  repo's own fetch, so making it needs no credentials either
  ([`gitx.Repo.SyncMirror`](../internal/gitx/mirror.go)).
- **A bead keeps its workspace while it is in implement; nothing else
  does.** A stopped or failed run's commits and session are there for the
  next; the workspace goes when the bead is handed over, dropped or closed.
  Each review and refinement round clones afresh, and the dispatcher's start
  removes those rounds' workspaces and every agent container left running.
  A docker failure to run a step or the agent is an interruption, not the
  run's failure ([`pipeline.InfraFailure`](../internal/pipeline/container.go)).
- **Changes to `.github/` need the bead's say-so.** Workflows run with the
  repo's secrets, so a run whose commits touch `.github/` hands nothing
  over unless the bead is labelled `allow:github`; otherwise the lead is
  asked ([`pipeline.GuardWorkflows`](../internal/pipeline/container.go)).
- **There is no switch back to the host.** `factory run` refuses to start
  until `factory doctor` passes. agy's usage probe still runs on the host,
  signed in there.
- **A repo's recipe adds tools, never permissions.** Its
  `.devcontainer/devcontainer.json` names an image or a Dockerfile; the
  runtime keys are ignored ([`LoadRecipe`](../internal/container/recipe.go)).
  Repos without one use the default image ([container/Dockerfile](../container/Dockerfile)).
  A recipe Dockerfile builds on `factory-base`, the Dockerfile's `base`
  stage, which the factory builds first: `FROM factory-base` gives it the
  agents and their plugin. The recipe is read from the base branch, never
  from a run's branch.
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
