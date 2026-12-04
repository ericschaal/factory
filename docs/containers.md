# Agent containers

Agent runs are moving into throwaway Docker containers, so an agent may do
anything inside one (sudo, ports, temp files, the open web) while the host,
the local network and the lead's credentials stay out of its reach. The
factory drives the `docker` CLI only ([internal/container](../internal/container)).

## Decisions

- **No credentials enter a run.** No git credentials, GitHub token or SSH
  agent: a run clones the host's bare mirror, and the host pushes its
  result with its own credentials.
- **A run's result leaves as a stream, never as files.** A container with
  no network and the run volume read-only prints a git bundle on stdout; the
  host writes it to a file it made and fetches that with hooks off, the file
  transport only, fsck on and no tags
  ([`gitx.Repo.FetchBundle`](../internal/gitx/bundle.go)). An output folder
  the run could write would let it pose a repository as the bundle and run
  code on the host through its config; a fetch with tags would plant them.
- **A repo's recipe adds tools, never permissions.** Its
  `.devcontainer/devcontainer.json` names an image or a Dockerfile; the
  runtime keys are ignored ([`LoadRecipe`](../internal/container/recipe.go)).
  Repos without one use the default image ([container/Dockerfile](../container/Dockerfile)).
- **The firewall lives below docker.** Runs share a bridge network with no
  traffic between containers, and iptables rules on the docker host keep
  every container, `docker build` included, off private addresses and the
  host itself. `factory doctor` checks it from inside a container.

## Set up the runtime

**Mac:** a dedicated [Colima](https://github.com/abiosoft/colima) profile,
`factory`, whose VM shares only `~/.factory/mirrors`, read-only, and sets the
firewall on every boot ([container/colima-factory.yaml](../container/colima-factory.yaml);
size its CPU, memory and disk for your run slots). `factory doctor` prints
the commands that create it.

**Linux:** plain Docker, with the same firewall rules on the host, which
`factory doctor` prints. Rootless Docker is not verified yet.

Then run `factory doctor` until every check says ok.
