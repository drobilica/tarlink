# Security model

TarLink relies on a narrow manifest language, verified bytes, constrained extraction, explicit ownership, and atomic filesystem changes.

## Network and registry

- The official registry URL is compiled into the program. Arbitrary registries and manifest locations are not accepted. The separately enrolled [private Recit authority](private-recit.md) is the sole narrowly scoped exception, available only through explicit private lifecycle commands.
- Registry and release traffic uses HTTPS. Release redirects must remain valid HTTPS URLs and are capped at five; a digest authenticates the final bytes independently of redirect hosting.
- Connect, TLS handshake, response-header, and overall timeouts bound waits.
- Registry update discovery selects only compiled reviewed GitHub repository rules. Manifest URLs are diagnostic evidence for uncovered sources, never authority for new API or artifact requests. Metadata requests reject redirects, examine at most 100 releases in two pages capped at 4 MiB each, and use a 30-second request timeout. Optional `GH_TOKEN` authentication is confined to the fixed GitHub API endpoint. Per-scan memoization is disposable and cannot approve or install candidates.
- Registry responses are limited to 64 MiB. Application downloads are limited to 8 GiB.
- Valve runtime downloads and cumulative extracted bytes are limited to 2 GiB.
- Each application release declares an exact lowercase SHA-256 or SHA-512 digest approved in the official registry. Maintainers may calculate it from the exact official upstream HTTPS artifact; verification still completes before extraction or activation. Other algorithms, missing verification, and malformed digests are rejected.
- Version-5 manifests may retain multiple approved releases independently for each exact platform, but every historical release has the same exact URL, digest, archive, and informational origin metadata checks. Explicit channel heads and opaque exact versions are resolved only from the validated official registry; freshness candidates cannot alter trusted release metadata. A release may explicitly declare one nested archive layer, which shares cumulative extraction limits with its outer archive.
- AppImage releases are accepted only as verified, little-endian 64-bit ELF Type 2 artifacts matching the target architecture. TarLink stores them as opaque regular files, never executes, mounts, or extracts them, and rejects Type 1 markers and malformed headers.
- Remote desktop icons are HTTPS-only `.png` or `.svg` downloads capped at 4 MiB, verified against the manifest's lowercase SHA-256, and retained byte-for-byte inside each fingerprinted version payload so activation and rollback need no network. PNGs must carry a valid signature and IHDR header with square dimensions from the supported hicolor set; the size is read from the header, never decoded from image pixels. SVGs must be well-formed UTF-8 XML rooted in the SVG namespace and are limited to static vector elements and attributes. DTDs/directives and custom entity declarations are rejected; only predefined/numeric XML character references are parsed, and undefined entities fail. Processing instructions other than a valid optional XML declaration, scripts, event handlers, foreign/active elements, embedded image/object content, stylesheets, and external or non-local resource references are rejected. SVG parsing has byte, element, token, attribute, and nesting limits. TarLink never rewrites accepted SVG bytes. AppImages remain opaque and may only use a verified remote icon, which is downloaded and validated separately from the opaque payload; an archive-contained icon path inside an AppImage is rejected because no extracted tree exists.
- Registry generations contain revalidated `apps/` and optional `runtimes/` trees plus private refresh metadata. The active pointer must be relative and remain below `generations/`.
- A missing registry is fetched automatically. Explicit refresh always fetches the current official registry. Each activated cache generation stores the successful UTC check time as private metadata; failed stale or explicit refreshes cannot advance that time or replace the last successfully validated cache.
- XDG data, state, and cache homes must be absolute paths below the user's home and cannot contain control characters. Managed directory chains are checked without accepting symlink components before mutation.

Static artifact repositories are byte sources only. Their strict descriptor is
`{"format":"content-repository","version":1}`; unsupported versions,
unknown descriptor fields, oversized descriptors, unsafe filesystem entries,
extra public-tree entries, and objects whose full content hash does not equal
their path are rejected. Initialized repositories use non-secret `0755`
directory permissions and `0644` descriptor/object permissions so a separate
static reader such as nginx can serve the completed tree; sync locks and
staging remain private. HTTPS source URLs may have a path prefix, and object
URLs are formed below that prefix. Application, runtime, icon, and repository
acquisitions use the canonical
verified-blob cache at `artifacts/v1/<algorithm>/<digest>` first, then ordered
configured repositories, then the exact upstream URL recorded by the validated
official registry. A cache hit is accepted only after the opened descriptor's
full content is re-hashed to the requested digest without following symlinks. Repository body-read,
truncation, size, and digest failures are ordinary source failures and fall
through to the next source; cancellation and destination-write failures stop
the operation. A malformed optional `repositories.json` is retained as an
acquisition error rather than being partially or silently used, while local
lifecycle commands can still start. Explicit `--offline` installation and
repair require the validated local official catalog and verify the complete
selected artifact/runtime/icon closure from cache or filesystem repositories
before application changes. Stale valid metadata remains usable without
advancing checked-at; missing/invalid metadata cannot bootstrap. HTTPS sources
are skipped, and every download HTTP entry point rejects requests. Advisory
version checks are suppressed, and the core also refuses explicit registry
refresh and self-upgrade. The CLI rejects other operations with this flag.
Preflight can populate the disposable cache and create locks, but cannot approve
metadata or bypass digest, resource-limit, ownership or extraction controls.
Materialization verifies again on use, including after preflight. See
[Offline acquisition](architecture.md#offline-acquisition).

The official registry is the default artifact-approval boundary. The explicit private Recit route has its own fixed, enrolled authority and never alters official catalog resolution. Schema-v5
`verification.source` records an official upstream release or artifact origin
for reviewer context; it is not an assertion
that upstream published a checksum. TarLink does not fetch or cryptographically
bind it at runtime, and manifests cannot turn it into a command. The official
registry branch is a trusted, mutable catalog rather than signed metadata:
compromise of that registry can replace both an artifact URL and its digest and
is outside the current authenticity guarantee.

## Static repository operation

Static repositories are untrusted content stores, never registry authorities.
TarLink accepts only the exact descriptor format/version, rejects unsafe
filesystem entries, reads opened regular files into private same-filesystem
temporary files, verifies the requested digest, and atomically publishes the
object. A corrupt required object can be repaired only by verified replacement;
a missing or corrupt desired object is never repaired from the destination
repository's own bytes. Repository sources are attempted
in configured order after local cache verification, and failures are visible
without weakening HTTPS, cancellation, size, or digest checks.
Repository dry-runs read the already validated local registry generation and do
not refresh it; without such a generation they report the missing state instead
of silently downloading one.

`tarlink repository sync` is additive-only: no valid artifact is deleted,
including objects absent from the registry or outside the selection. Unsafe
entries abort before mutation. Failures preserve pre-existing valid objects
and report truthful partial counters, including `removed=0`. Temporary free
space is required; manifests do not declare artifact sizes. Status, verify,
and dry-run never mutate persistent content and snapshot under the writer
lock with a bounded wait. See the [repository contract](filesystem-layout.md#static-artifact-repositories)
for selection, output fields, and exit codes.

## Valve Steam Linux Runtime

TarLink uses exact digest-pinned Valve Steam Linux Runtime deployments and
deliberately treats Valve's `_v2-entry-point` as a versioned de-facto
integration interface. Valve does not guarantee Steam-independent third-party
invocation. TarLink bounds this risk with immutable runtime pinning, a compiled
adapter, and validation before each runtime version is admitted.

Only the compiled `steam-linux-runtime` backend can invoke this interface. It
uses the fixed `--verb=waitforexitandrun --` form; manifests cannot select
another executor, `run` verb, pressure-vessel program, command, environment,
mount or hook. The deployment is trusted only after its registry-pinned
SHA-256 verifies. Its extraction policy permits the regular files,
directories, and contained relative symlinks required by the official Valve
deployment, while rejecting hardlinks, ownership metadata, special files and
special mode bits. This compatibility runtime is not a TarLink security
sandbox and does not promise isolation from the user's home, network, display,
audio, DBus or devices.

## Application archive policy

Accepted formats are exactly `tar.gz`, `tar.xz`, and ZIP, and the declared format must agree with content magic.

| Resource | Limit |
| --- | ---: |
| Compressed archive bytes | 8 GiB for applications; 64 MiB for registry refresh |
| Entries | 100,000 |
| Extracted bytes | 24 GiB |
| One regular file | 8 GiB |
| Entry path | 4,096 bytes |
| Path depth | 64 components |
| XZ dictionary | 1 GiB |

For application archives, names must be valid UTF-8, relative, slash-separated, canonical, NUL-free, and free of empty, `.` and `..` components. Unix absolute, drive-qualified, UNC, and backslash-containing names are rejected. Duplicate names and file/directory collisions are errors.

For application archives, regular files and directories are materialized directly. Bounded POSIX PAX global metadata records create no filesystem object. A symbolic link is accepted only when its target is one canonical component in the same directory; every complete link chain must end at an extracted regular file. Links cannot be extraction parents. Absolute, traversing, cross-directory, dangling, cyclic, and directory links are rejected. Hardlinks, devices, FIFOs, sockets, special permission bits, and unknown entry types are rejected. Valve runtime archives use their separate dedicated allowlist described above.

Files are created exclusively and every parent is checked with `lstat`. Archive directories become `0755`; files become `0644` or `0755` when the portable archive marks them executable. Ownership metadata is never preserved, and the declared primary executable is validated independently.

## Local ownership and lifecycle

Effective UID 0 is rejected. State uses a temporary file, flush, atomic rename, and directory `fsync`. Active-version links are relative and replaced atomically. Only the current and one previous validated version are retained.

Update previews acquire no application artifacts. Application state and
approved target identities are frozen for review, then revalidated under the
lifecycle lock before any update begins. Public plan fields are checked against
the private in-memory review snapshot; JSON output cannot be imported as an
approval source. The normal digest, extraction, ownership, activation, and
retention controls apply to each planned update. A stale review is rejected
before acquisition; independent operational failures can leave a truthful
partially completed batch. See [Update planning](architecture.md#update-planning).

Explicit `repair <app>` resolves the installed version, channel and fingerprint
through the official registry, then rechecks state under lifecycle and
application locks. It verifies bytes through the normal bounded materializer,
restores missing integration entries, and replaces an existing payload using
atomic Linux directory exchange. Missing payloads use rename. Conflicting
integrations, symlink components, unexpected active pointers, corrupt state,
and changed package identities are refused. Failure rolls back publication;
if restoration fails, the original staged payload is retained and reported.
Repair leaves state and the previous payload unchanged and does not replace
damaged existing shared runtimes. A separate `runtime repair <app>` operation
requires an exact catalog-approved package and matching shared runtime identity.
The activation journal supports explicit offline recovery after interrupted
publication. The same-user local integrity inventory detects drift and cannot
authenticate a publisher. Portable AppImage data blocks destructive maintenance
when detected. See the
[repair flow](architecture.md#repair-flow).

State is accepted for removal only when its application ID, versions, executable, executable integration, optional desktop integration, icon destination/source metadata, and ownership digests match the canonical current-user layout. Existing integrations are validated before deletion. Missing integrations make interrupted cleanup retryable; replacements or modifications are conflicts. Application roots and TarLink product roots are removed through containment and symlink checks that never select their broader parent directories. Full purge includes the config product root containing `repositories.json` and its lock. Icon sources are regular files below the verified application root; icon destinations are fixed hicolor `scalable/apps` (bundled or verified remote SVG), `48x48/apps` (archive rasters), or the inferred `WxW/apps` (verified remote PNGs) paths.

The shell installer records a private, atomic SHA-256 marker for the canonical TarLink binary. A fresh install replaces an unowned regular file or symlink at the canonical binary path (staging the previous file aside so a failed install can restore it) and replaces an orphan marker; directories at the canonical path are refused, as are symlink components in the binary, state, and marker paths. Bootstrap removal still requires a regular, non-symlink marker whose exact lowercase digest matches the binary; XDG state paths remain absolute, clean, below `HOME`, and free of symlink components. This self-upgrade marker and the official TarLink release contract remain SHA-256-only.

Corrupt, unparseable, or layout-invalid state records, untracked application directories, and unexpected entries inside managed product roots no longer stop full purge. Removal degrades to the exact TarLink-owned product paths plus only the integrations proven by canonical path and content markers — `~/.local/bin` links whose targets resolve inside the app payload, and the canonical desktop entry carrying TarLink's `X-TarLink-AppID` marker while referencing the payload — and never removes icons or anything else it cannot prove; unprovable leftovers stay in place and are reported as warnings. Integration conflicts and partial cleanup errors still stop the final product-root cleanup, and the shell does not remove the TarLink binary after such a failure.

## TarLink self-upgrade

Self-upgrade accepts only strict stable `vMAJOR.MINOR.PATCH` releases from the
official TarLink GitHub release channel. It requires the canonical regular
`~/.local/bin/tarlink`, a matching private install marker, Linux amd64/arm64,
HTTPS downloads, a strict checksum entry, and a verified SHA-256 digest. The
new executable is staged in the destination directory and atomically replaces
the old one; marker publication is transactional and failures restore the old
binary. Development, symlinked, unmarked, mismatched, or otherwise unowned
installations are refused.

## Explicit exclusions

TarLink has no telemetry, plugins, manifest-controlled arbitrary command arguments, hooks, custom destinations, automatic updater, daemon, background updater, system-wide installation, or operating-system package manager. It uses no CGO. The sole external execution interface is the compiled, locally validated Valve v2 adapter described above; it accepts only the stored application executable plus user launch arguments, with no shell. Self-upgrade is explicit only; it never executes or restarts the replacement binary.

TarLink proves that downloaded bytes match the reviewed registry digest. This is
integrity verification, not publisher authentication: TarLink does not
independently prove that the registry or upstream publisher is uncompromised.
Exact platform and runtime-closure checks address compatibility, not isolation;
TarLink does not sandbox the installed application at runtime.

## Installed payload baselines

`verify` detects drift from a locally recorded installation baseline, including
opaque AppImage byte changes. The baseline is created only in the private verified
materializer and is published with its payload. Missing or invalid baselines
remain unavailable; verification never accepts current bytes as a new baseline.
File reads are confined, bounded, cancellable, and reject hardlinked/special files;
symlink target strings are compared without traversing them. AppImage portable
`.home` and `.config` directories are excluded. The check is read-only, offline,
and does not block launch or repair automatically. It does not authenticate a
self-update, distinguish benign changes from corruption, or verify shared
runtimes. The local user can modify both payload and inventory; this is no new
trust root or protection against a compromised local account. Concurrent writes
can require a rerun. See [Installed payload verification](architecture.md#installed-payload-verification).

## Private Recit exception

The separately reviewed [private Recit contract](private-recit.md) binds one
immutable GitHub repository ID, fixed owner/name/catalog path and application ID.
Credentials are confined to fixed API requests, stripped from artifact redirects,
and never persisted. State/fingerprint authority prevents private/public takeover.
Private bytes and catalog metadata stay in separate private cache paths; ordinary
static artifact repositories remain byte-only sources. Explicit offline private
operations require already validated private authority and verified cached bytes.
