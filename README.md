# TarLink

A rootless Linux application manager for verified portable software.

TarLink installs user-owned applications from the
[official registry](https://github.com/drobilica/tarlink-registry), verifies their
exact bytes, and activates them atomically. It retains the current version and
one previous version for rollback, without `sudo`, a daemon, or system-wide
installation. Linux amd64 and arm64 are supported when upstream artifacts exist.

## Quick start

Choose a stable tag from [GitHub Releases](https://github.com/drobilica/tarlink/releases).
To inspect the installer first, download `install.sh` from that tag into a
new directory, read it, then run `sh install.sh "$tag"` with the same tag
in the shell variable `tag`. The script and checksums share a publisher.
See the [delivery trust decision](docs/delivery-trust-decision.md).

For a quick install using the current main-branch script:

```sh
curl -fL --proto '=https' --tlsv1.2 https://raw.githubusercontent.com/drobilica/tarlink/main/install.sh | sh
```

Install an application or open the interactive TUI:

```sh
tarlink install blender
tarlink
```

The installer resolves the latest stable release and verifies its official
binary against `checksums.txt`. Updates to TarLink itself are explicit:
`tarlink self update`
verifies and atomically replaces the canonical owned binary.

To remove TarLink and every managed application:

```sh
curl -fL --proto '=https' --tlsv1.2 https://raw.githubusercontent.com/drobilica/tarlink/main/uninstall.sh | sh
```

Uninstallation leaves files it cannot prove TarLink owns and reports warnings.
See [GitHub Releases](https://github.com/drobilica/tarlink/releases) for release
notes. TarLink is pre-1.0; manifest and command interfaces may change.

## Everyday use

```sh
tarlink search <query>
tarlink list
tarlink list --available
tarlink install <app>...
tarlink update <app>
tarlink update --all --dry-run
tarlink update --all --dry-run --json
tarlink rollback <app>
tarlink uninstall <app>...
tarlink doctor
tarlink doctor <app> --json
tarlink verify <app>
tarlink verify --all
tarlink repair <app>
```

In v0.20, `list` reads every installed application from local state, including
private and withdrawn applications. Use `list --available` for catalog browsing.
The separate `installed --json` interface keeps its versioned consumer schema.
Bare `update` is rejected. Choose an application, `--all`, or `self update`.

Registry-dependent commands refresh the official catalog when needed;
`tarlink refresh` and online update plans with official applications always
check it explicitly. Both single and bulk updates report fallback to the last
verified catalog. Private applications require explicit private updates. `tarlink doctor` audits managed
state, payloads, executable links, and desktop integration without running apps.
Use `tarlink repair <app>` to restore the exact installed package and missing
integration entries without changing its pin or rollback history. Repair needs
valid installed state and the same package fingerprint in the approved catalog;
it refuses conflicting files. It restores the current application payload,
not a lost previous payload or a damaged existing shared runtime. PATH conflicts
are reported before installation.

`tarlink verify <app>` (or `--all`) compares current and retained previous
application files against their local installation baselines, entirely offline
and without changing files or blocking launch. It reports changed contents,
permissions, symlink targets, missing files, and unexpected files. AppImage
self-updates report **changed**, which does not by itself mean corruption;
adjacent `appimage.home` and `appimage.config` portable data are excluded.
Baselines are recorded by new installations and repairs; older payloads report
**unavailable** until explicitly repaired or replaced by an update. Verification
returns exit code 13 for differences or unavailable checks. Verification also checks each referenced shared runtime once.
Use `doctor` for integration checks. External user data is outside this audit.
Concurrent writes can require a rerun.

### Recovery and storage

- Close applications before changing packages. Move adjacent `appimage.home`
  and `appimage.config` data outside the managed tree first. TarLink refuses
  replacement and removal when these paths are detected. Other files written
  into managed packages can still be lost, including self-updated binaries.
- After interrupted activation, inspect `tarlink doctor`, then run
  `tarlink recover`. Recovery is local. It checks the recorded package,
  activation and integrations, and refuses ambiguous repairs. Preserve the
  journal and affected files if recovery reports a conflict.
- `tarlink runtime list` shows applications sharing each deployment.
  `tarlink runtime verify` checks those deployments. Close all affected apps
  before `tarlink runtime repair <app>` or add `--previous` to select the
  runtime retained for rollback. Repair uses the exact approved official
  application identity in the local catalog. Refresh it first if missing.
- `tarlink storage` reports logical file sizes. `tarlink cache clean --dry-run`
  previews removal of cached artifact bytes. `tarlink cache clean` removes
  those objects, including private cache copies. Installed packages, rollback
  payloads, runtimes, registry metadata and external repositories stay in place.
  Offline replay can lose access to its only local artifact copies.

`update --dry-run` previews current and target versions, channels, package
fingerprints, runtime changes, pin skips, resolution failures, and the package
retained for rollback. It may refresh catalog metadata but does not acquire
application artifacts or change installed applications. `--json` is available
with `--dry-run` and emits one schema-version-1 plan; resolution errors return
nonzero after printing the plan. A later CLI update creates a new plan. The TUI
shows a resolved update plan before confirmation and applies that same plan.
Updates recheck installed state and approved target fingerprints under the
lifecycle lock before acquisition, rejecting stale plans before any update.

In the TUI, navigate with `↑`/`↓` or `j`/`k`, open details with `Enter`, and select
applications with `Space`. Batch installs show the resolved set for confirmation.
Operations keep the current workspace visible, with progress and results docked
above the footer. `Esc` cancels a running operation; `PgUp`/`PgDn` scroll long
operation results. Successful installs refresh the details and available actions.
Use `tarlink --help` or the [CLI reference](cli/README.md) for all commands,
including channels, pinning, registry maintenance, and static artifact mirrors.
Generate shell completions with `tarlink completion <shell>`.

### Offline installation and repair

```sh
tarlink --offline install <app>
tarlink --offline install -f tarlink.lock
tarlink --offline repair <app>
```

Prepare the machine's official catalog with `tarlink refresh` while online.
Application, exact runtime, and remote icon artifacts must already be in the
verified cache or a configured filesystem repository. To prepare a local
repository, use `repository init`, `repository sync`, and `repository add` as
described in the [repository guide](docs/filesystem-layout.md#static-artifact-repositories).

Offline mode accepts the validated local catalog regardless of age, without
refreshing it or advancing its check time. It skips HTTPS repositories and
blocks upstream downloads and advisory version checks. All selected artifacts
are verified before applications change; missing or corrupt resources are
reported by application, resource kind, algorithm, and digest. Preflight may
populate or repair the disposable cache from local repositories. The normal
ownership, extraction, atomic activation, and rollback checks still apply.
The flag supports only `install` and `repair`, including batch/lock installs;
other operations are rejected. A local mirror alone cannot replace missing
approved catalog metadata.

### Snapshots and composition

```sh
tarlink lock
tarlink lock check tarlink.lock
tarlink install -f tarlink.lock
tarlink installed --json | tarlink-data sync
```

`lock check` validates offline resource availability against local metadata and
may populate the cache from configured filesystem repositories. It reports
private entries for manual installation. It cannot predict later extraction,
free space or integration conflicts.

A lock records exact platforms, channels, versions, and package fingerprints.
Replay resolves entries through the official catalog, rejects changed package
identities, and leaves extra installed applications alone. It requires the
approved registry metadata, including in offline mode; the lock itself is not
an artifact or metadata backup.
`tarlink installed --json` provides a versioned machine interface; `tarlink-data`
is a separate application-data resolver.

## Security

The official registry approves artifact URLs and SHA-256 or SHA-512 digests.
Downloads use HTTPS and exact-byte verification before safe, bounded extraction
or opaque AppImage installation. Configured static repositories supply bytes
only; they cannot approve applications. Lifecycle changes use ownership checks,
locks, staging, and atomic publication. Manifests cannot run installation hooks
or arbitrary commands.

Digests prove agreement with trusted metadata, not independent publisher
authentication. The official registry and TarLink release channel remain trusted,
publisher-controlled sources. TarLink does not sandbox applications: launched
applications run with the user's permissions.

## Documentation

| Topic | Guide |
| --- | --- |
| Architecture and lifecycle | [Architecture](docs/architecture.md) |
| Enforced guarantees and limits | [Security model](docs/security-model.md) |
| Trust boundaries and adversaries | [Threat model](docs/threat-model.md) |
| Manifest contract | [Schema v5](docs/manifest-v5.md) |
| Owned paths and static artifact repositories | [Filesystem layout](docs/filesystem-layout.md) |
| Registry research and onboarding | [Registry research](docs/registry-research.md) |
| Complete command tree | [CLI reference](cli/README.md) |
| Development and validation | [Contributing](CONTRIBUTING.md) |
| Vulnerability reporting | [Security policy](SECURITY.md) |

The live catalog is maintained in the
[official registry](https://github.com/drobilica/tarlink-registry).
Report other problems through [GitHub Issues](https://github.com/drobilica/tarlink/issues).

## License

[Apache-2.0](LICENSE). See [NOTICE](NOTICE) for attribution.
