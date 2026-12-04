# Agent containers

Agent runs are moving into throwaway Docker containers, so an agent may do
anything inside one (sudo, ports, temp files, the open web) while the host,
the local network and the lead's credentials stay out of its reach. The
factory drives the `docker` CLI only ([internal/container](../internal/container)).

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
- **A repo's recipe adds tools, never permissions.** Its
  `.devcontainer/devcontainer.json` names an image or a Dockerfile; the
  runtime keys are ignored ([`LoadRecipe`](../internal/container/recipe.go)).
  Repos without one use the default image ([container/Dockerfile](../container/Dockerfile)).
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
