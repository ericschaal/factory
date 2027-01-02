# Agent workspaces

[Docker](../internal/container) is the default. A native app also needs a
desktop where an implementer can launch the app, interact with it and inspect
the result. [Tart](../internal/tart) gives each such job its own Mac. Keeping
[planning on Docker](../internal/pipeline/schedule.go) leaves scarce Mac
slots for implementation and review.

## Project tools

Tool versions belong in [mise](https://mise.jdx.dev/dev-tools/mise-lock.html)
so developers and agents can share a lockfile. Factory-specific choices belong
in [`.factory/workspace.toml`](../internal/config/workspace.go), independent of
the editor. See [`factory prepare --help`](../cmd/factory/prepare.go) for examples.
Existing [devcontainer recipes](../internal/container/recipe.go) remain useful
for custom Linux packages and Dockerfiles.

We want to share installation costs across beads without sharing work or
sign-ins. Review a setup change as build code before merging it. The
[setup script](../container/prepare.sh) needs the project as its build tools
see it. Using a temporary snapshot and [dependency files](../internal/pipeline/workspace.go)
for cache invalidation avoids maintaining a second list of assets or rebuilding
for UI edits. Keep package caches outside that snapshot. Only a
successful build should displace the last [prepared Mac](../internal/dispatch/tart_image.go).

Treat a Mac template like an immutable OS image. Start with a signed-out
Apple silicon Xcode guest with the Tart guest agent, an available iPhone and
the project's simulator runtime. See the [guest setup](../container/tart-setup.sh)
and optional [Android setup](../container/tart-android.sh). Software emulation
in a Mac guest can take several minutes to boot. Use a new clone for upgrades
so [its identity changes](../internal/tart/disk.go). The
[host's approved names](../config.example.toml) let projects choose a toolchain
without giving a repository access to arbitrary personal VMs.

## Decisions

- **Git credentials stay on the host.** The read-only [mirror](../internal/dispatch/workspace.go)
  lets a run clone without the user's GitHub token or SSH agent.
- **The workspace is the boundary.** A model needs its dedicated sign-in
  inside [Docker](../internal/agent/container.go) or [Tart](../internal/agent/tart.go).
  Keep provider credentials out of reusable images. A [guest network proxy](../internal/tart/network.go)
  puts Mac traffic through the same Docker firewall and avoids a direct
  bridge to the host LAN.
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
  ([`ServeDoor`](../internal/door/relay.go)): no port, no socket mount.
  Nothing the session makes carries the factory home's label, so a starting
  dispatcher's sweep leaves it alone; the next `factory plan` removes what a
  killed one left. Its transcript leaves as a stream, like a run's result.
- **A live Codex session starts no MCP server but the factory's.** The
  sign-in alone brings more: Codex starts the servers of the plugins and
  apps installed on the signed-in ChatGPT account, and those the clone's
  `.codex/config.toml` configures. The first are turned off as features, the
  clone's by Codex's own allowlist
  ([`Codex.InteractiveArgs`](../internal/agent/codex_session.go)).
- **A run's result leaves as a stream.** The host writes a git bundle to
  a file it made and fetches that as hostile input
  ([`gitx.Repo.FetchBundle`](../internal/gitx/bundle.go)). An output folder
  the run could write would let it pose a repository as the bundle and run
  code on the host through its config; a fetch with tags would plant them.
- **Keep Git in the workspace.** A clone's configuration can run code,
  so [Docker](../internal/dispatch/docker.go) and [Tart](../internal/dispatch/tart.go)
  run Git on the agent's side of the boundary.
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
- **There is no switch back to the host.** Even a
  [quota probe](../internal/dispatch/workspace.go) needs an isolated workspace
  to use an agent's sign-in.
- **A recipe adds tools, never permissions.** The
  [Docker layer](../container/layer.Dockerfile) needs Debian or Ubuntu for
  glibc and apt-get. Use a digest to pin an external base. The
  [default branch](../internal/dispatch/image.go) owns workspace choices
  so a bead cannot change its own runner.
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
