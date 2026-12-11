# Beads 1.4.0 upgrade for Factory

Beads released 1.4.0 on December 10, 2026. It is the first stable 1.4 release and differs from
rc.4 only in its version stamp. The tagged changelog's four candidate sections cover the
changes from 1.3.4. The stable notes and rc.4 correct earlier guidance about reading an
unmigrated database, downgrade behavior, and version markers. [Stable
release](https://github.com/gastownhall/beads/releases/tag/v1.4.0) · [Tagged
changelog](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140---2026-12-10)

| Candidate | Changes carried into stable |
| --- | --- |
| [RC 1](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140-rc1---2026-11-12) | Introduced schema v74, explicit consent, the Dolt floor, endpoint pinning, the experimental HTTP backend, history and retention options, and the bulk of the fixes. |
| [RC 2](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140-rc2---2026-11-13) | Fixed GitHub label sync and lookup behavior, removed remote URLs from server-mode pull merge messages, tightened backup restore, and updated the build toolchain. |
| [RC 3](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140-rc3---2026-11-18) | Removed remaining issue content from exported telemetry and corrected release-candidate version ordering. |
| [RC 4](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140-rc4---2026-11-20) | Routed the preferred Go opener through the proxy and corrected migration refusal guidance, especially for remote-backed proxy stores. |

## What changes for Factory

| Area | Release impact |
| --- | --- |
| Store schema | A 1.3.x store moves from v66 to v74, or from v53 for 1.2.2 and 1.1.x. Beads 1.4.0 refuses reads as well as writes before consent, including export and backup. The migration is one-way. An old binary can still write a migrated proxied store, so coordinate the cutover for every client. [Release notes](https://github.com/gastownhall/beads/releases/tag/v1.4.0) |
| Dolt | The embedded engine moves to Dolt 2.6.0. Outside embedded mode, both the running server and the CLI on PATH must be at least 2.6.0. Factory's 2.7.8 pin already meets that floor. The Factory checkout is configured for embedded Dolt and the dispatch test fixtures use proxied Dolt, so exercise both. [Upstream upgrade notes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#before-you-install) · [Checkout configuration](../.beads/metadata.json) · [CI pins](../.github/workflows/ci.yml) · [Dispatch fixtures](../internal/dispatch/bdtemplate_test.go) |
| Linux amd64 packaging | The checksummed 1.4.0 archive declares an x86-64-v3 ISA requirement in its ELF metadata. The 1.3.4 archive declared the x86-64 baseline. The arm64 Colima build passed, while its amd64 emulation rejected the 1.4.0 binary at startup. Verify on a native v3-capable amd64 runner before merging the pins. Use the native arm64 image on Apple Silicon. [Release archives](https://github.com/gastownhall/beads/releases/tag/v1.4.0) |
| CLI and JSON | Use full IDs for comments and to avoid ambiguous partial IDs. Partial-ID notices go to stderr. Repeated status, state and ID filters now union, while several conflicting list flags are rejected. Notes require explicit overwrite or clear flags. Claim and close can now refuse unsatisfied external capabilities. Heartbeat refusal text changed with the same JSON and exit codes. Factory's dispatcher uses the CLI wrapper. Its implementation and review skills delegate Beads writes to the dispatcher. [Script and agent changes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#changed-behavior-for-scripts-and-agents) · [Factory wrapper](../internal/beads/beads.go) |
| Shared configuration | Workspace `.beads/.env` no longer expands variables and rejects executable overrides and some sensitive keys. For eligible custom endpoints, confirm the destination in the shell or per-user config before Beads sends a password or tracker token. For a non-loopback Dolt server, confirm `BEADS_DOLT_SERVER_HOST` through a trusted source. Check operator and service environments as well as interactive shells. [Security behavior changes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#security-changes-you-may-notice) |
| Remote and proxied operation | A proxy data port accepts Beads clients, so use `bd sql` for ad hoc queries. An unreachable external upstream now fails quickly in proxied mode. Push, pull and fetch for an externally managed server can run on that server and require server-side credentials. Least-privilege pull accounts may need `EXECUTE` on `dolt_fetch` and `dolt_merge`. [Server behavior changes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#server-proxied-and-remote-setups) · [RC 2 upgrade notes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#140-rc2---2026-11-13) |
| Go and HTTP integrations | Beads adds methods to its storage interface and introduces the experimental HTTP backend, `bd connect`, and `backend/http`. RC 4 makes `beads.OpenBestAvailable` use the proxy for a proxied workspace. The other Go openers still bypass it. These are relevant if Factory later adopts a library or HTTP client. Upstream recommends Go 1.27.4 or newer to build Beads from source. [HTTP and Go upgrade notes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#http-backend-experimental-bd-serve-and-the-go-library) · [RC 4 proxy fix](https://github.com/gastownhall/beads/pull/8412) · [Factory wrapper](../internal/beads/beads.go) |

## Features and fixes worth using

- **Readiness diagnostics.** `bd blocked --flags` checks effective blocked state for IDs
  supplied on stdin and `--raw` inspects the stored flag on local and proxied workspaces. `bd
  ready --explain --json` exposes pinned and open dependencies. Use these during cutover when
  a bead unexpectedly disappears from ready work. A capped JSON ready page and its total now
  come from one query and one snapshot. Benchmark Factory's actual polling before changing its
  query strategy. [RC 1
  additions](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L1935-L1957) ·
  [Ready query change](https://github.com/gastownhall/beads/pull/6731)
- **Parent and list queries.** Proxied `bd list --parent` now finds children whose prefix
  differs from their parent's. Parent-scoped ready and blocked queries also use indexed
  descendant traversal. The separate same-store, cross-prefix `blocks` bug still allows false
  readiness. Keep dispatch-critical blockers within one prefix or verify their status
  explicitly before relying on them. [Child listing
  fix](https://github.com/gastownhall/beads/pull/6130) · [Parent traversal
  fix](https://github.com/gastownhall/beads/issues/6128) · [Cross-prefix readiness
  issue](https://github.com/gastownhall/beads/issues/8299)
- **Maintenance commands.** `bd count` can filter by metadata key or value without fetching
  full beads. `bd label rename --dry-run` previews a repository-wide label rename and `bd
  label remove --prefix` removes a label family in one edit. Use these for operator
  maintenance and keep Factory's guarded state transitions in their existing single update.
  [Metadata count
  filters](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L2478-L2488) · [Label
  commands](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L2489-L2531) ·
  [Guarded update](../internal/beads/beads.go)
- **History and retention.** Versioned history is opt-in, single-writer, and has no backfill.
  The `bd versions` command is unavailable on proxied and HTTP workspaces. Retention can
  preserve closed types using `types.retained` or retire pruned IDs permanently with
  `--retain-ids`. Keep both opt-in during rollout. Journaled wisps can expose `arrival_seq`, a
  commit-order stamp that is absent on durable beads. Keep the existing Factory queue order.
  [History, retention and arrival
  sequence](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L1781-L1934)
- **Data recovery.** The upgrade can restore events missing on clones that adopted migration
  0062, fixes additional upgrade failures in older or drifted stores, and repairs stale-copy
  push and pull behavior against servers. Let migration finish before compacting or
  flattening. Use a cold backup for rollback, since a JSONL export omits the event log and
  Dolt history. [Migration
  fixes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#the-schema-migration) ·
  [Events recovery](https://github.com/gastownhall/beads/issues/7039) · [JSONL recovery
  limits](https://github.com/gastownhall/beads/issues/3884)
- **Credentials and telemetry.** Stable includes redaction of failing transfer URLs and
  server-mode pull merge messages, restricted HTTP settings writes, and reduced telemetry. RC
  3 removed remaining issue text from exported telemetry. Review old logs and remote history
  if a token was previously embedded in a URL or written through a settings endpoint, and
  rotate exposed credentials. Console tracing still has residual path and input exposure. [RC
  1 security
  changes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L1594-L1779) ·
  [Server-side pull fix](https://github.com/gastownhall/beads/pull/8438) · [RC 3 telemetry
  fix](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L877-L901) · [Console
  tracing issue](https://github.com/gastownhall/beads/issues/8509)
- **Tracker sync.** RC 2 fixes RC 1's GitHub label regression and makes failed repository
  lookups stop the sync instead of silently skipping linked issues. For stores using `bd
  github`, test the existing credentials and repository visibility before restarting automated
  sync. [Label fix](https://github.com/gastownhall/beads/pull/8429) · [Repository lookup
  fix](https://github.com/gastownhall/beads/pull/8437) · [Remaining unreachable repository
  issue](https://github.com/gastownhall/beads/issues/8436)

## Factory follow-ups

- **Use revision guards to close a race in operator actions.** The new
  `--if-revision` guard on `bd update` and `bd close` can make the final write
  conditional on the revision Factory just checked. This would protect Queue,
  Approve, and Drop from direct `bd` edits between Factory's read and write.
  Keep the board's content check for changes between display and click, and
  keep the backlog lock for Factory operations spanning multiple beads.
  Heartbeats and other incidental writes can advance the revision, so apply
  the new guard selectively and handle exit 13 as a stale edit. [Revision
  guard](https://github.com/gastownhall/beads/pull/7203) · [Queue and
  Approve](../internal/dispatch/plan.go) · [Drop](../internal/dispatch/drop.go)
- **Keep the CLI compatibility workarounds for this upgrade.** The 1.4.0
  update help still requires a field write with the assignee or status guard,
  so keep reasserting a guarded field for a label-only edit. Keep the
  remove-then-add path when changing a dependency's type, since adding a
  conflicting edge still fails. Keep the existing child listing to preserve all-status and unlimited results. [Factory CLI wrapper](../internal/beads/beads.go) ·
  [Dependency conflict behavior](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L5087-L5109)
- **Leave the HTTP path experimental.** The 1.4.0 HTTP server and backend
  add useful query and write coverage. Evaluate performance and CLI parity
  separately before changing the dispatcher transport. [Upstream HTTP
  upgrade notes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#http-backend-experimental-bd-serve-and-the-go-library) ·
  [Factory parity test](../internal/dispatch/bdserve_test.go)

## Rehearsal results

The macOS arm64 release archive passed an upgrade and restore drill on
disposable embedded and proxied stores, using Dolt 2.7.8 for the proxy. The
drill checked refusal at v66, explicit migration to v74, readiness changes
after closing a dependency, and preservation of comments, metadata, edges and
KV data. It also checked claim, heartbeat and guarded writes, then reopened
a cold backup with 1.3.4.

Factory's full race-enabled Go suite passed with 1.4.0 at `-parallel 6`.
One dispatcher timing test missed its deadline in the first run at default
concurrency, then passed three isolated runs on each version. Formatting,
vet, staticcheck and golangci-lint also passed.

The Linux arm64 devcontainer built and its tool check ran as the agent user.
The official Linux amd64 executable initialized, wrote and read an embedded
store under QEMU with x86-64-v3 features. Native amd64 CI is still the merge
gate for the pins. External servers and remote-backed clones require a
rehearsal of their own topology before cutover.

## Operator cutover

1. **Qualify the pinned binary in isolation.** Use a checksummed release archive on a
   temporary PATH. Run the normal Factory checks with fresh stores, then rehearse on an
   offline copy of a 1.3.4 store. Confirm a pre-consent read fails, migrate the copy, and
   verify issue reads, stage and readiness labels, comments, dependencies, guarded edits,
   lifecycle operations and KV data before trying a restore. Exercise the embedded and proxied
   routes. [Beads release archives and upgrade
   validation](https://github.com/gastownhall/beads/releases/tag/v1.4.0) · [Factory
   compatibility surface](../internal/beads/beads.go)
2. **Pause every writer and make a restorable backup.** Include Factory, agents, containers,
   hooks, scheduled jobs and any `bd serve` processes. Inventory the `bd` versions and store
   modes for all registered repositories. Run `bd where --json` with the old binary to
   resolve redirects to their actual stores. Use the existing version to take a cold copy of
   `.beads/` or sync a configured backup destination outside it. For shared or external Dolt,
   back up each database on the server. Keep that backup out of `.beads/backup`, which newer
   commands can replace. Retain the old binaries and verify recovery on a copy. [Stable backup
   and rollback
   notes](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#before-you-install)
3. **Clear standing consent and switch every client together.** Unset `BD_ALLOW_MIGRATE` and
   `BD_ALLOW_REMOTE_MIGRATE` wherever Beads runs. Check `which -a bd`, service environments,
   container images and CI. Make sure a nonembedded Dolt server is running the qualified
   version. In a proxied workspace, `bd dolt stop` allows the next command to start the proxy
   again. If Gas City shares a store, upgrade it to the 1.5.2 release first and follow its
   upgrade procedure. To defer the cutover, pin the installed Beads version or install an
   explicitly versioned archive. [Beads release
   notes](https://github.com/gastownhall/beads/releases/tag/v1.4.0) · [Gas City
   1.5.2](https://github.com/gastownhall/gascity/releases/tag/v1.5.2)
4. **Migrate deliberately.** The operator runs `bd migrate schema` once per database after the
   backup, client cutover and server restart. The command itself is consent and does not
   prompt. A remote-backed database with multiple clones needs one migrating clone. Sync all clones before the cutover. The migrating clone pushes after migration. Other
   clones pull with the old binary before their upgrade when the backend supports it. For another
   managed-local proxied clone with all its work pushed, rc.4 documents a cold fast-forward
   using Dolt directly. Stop if the clone has diverged. [Remote-backed upgrade
   procedure](https://github.com/gastownhall/beads/blob/v1.4.0/docs/getting-started/upgrading.md#remote-backed-databases-and-multiple-clones)
   · [Proxied adoption
   workaround](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#L699-L748)
5. **Verify before resuming the dispatcher.** Run `bd recompute-blocked` and `bd hooks
   install` once per workspace and refresh the agent setup in use. Compare representative
   issues and ready sets before and after the migration, then exercise a guarded Factory
   transition. An old version marker can remain after a successful migration. In embedded mode
   or ordinary server mode, bare `bd migrate` records it. Proxied mode refuses bare `bd
   migrate` and `bd doctor`, so validate the store through actual reads and writes. [After
   upgrading](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#after-upgrading) ·
   [Version marker and post-upgrade
   guidance](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#coming-from-13x) ·
   [Stale blocked flags](https://github.com/gastownhall/beads/issues/7037)

If the migration or validation fails, stop clients and restore the pre-upgrade backup before
reinstating the old binary. Restore an external database on its server. A localhost container
can look like a local server to the restore command, so the upstream workaround requires its
backup to be mounted at the same path on both sides. A swap back to 1.3.x alone leaves the
database migrated. [Stable rollback
procedure](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#before-you-install) ·
[Container restore
caveat](https://github.com/gastownhall/beads/blob/v1.4.0/CHANGELOG.md#known-issues)
