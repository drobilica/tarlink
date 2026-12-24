# Registry maintenance

The normal contribution path is intentionally short:

```text
choose an official portable Linux HTTPS artifact
        ↓
inspect/download it with bounded TarLink tooling and calculate its digest
        ↓
write the schema-v5 manifest
        ↓
tarlink registry validate .
        ↓
materialize changed artifacts through tarlink registry check
        ↓
commit / pull request
```

The official registry is the approval boundary. The exact artifact digest is
mandatory, but upstream does not need to publish a checksum file. For a newly
calculated pin, prefer SHA-256; existing valid SHA-256 and SHA-512 releases do
not need to be rehashed. Keep schema-v5 `verification.source` as an honest
official upstream release page or artifact-origin HTTPS URL. It is
informational metadata, not independent checksum provenance. Never fabricate a
checksum URL. When GitHub publishes a supported asset digest and inspection
verifies it, `registry inspect`, `registry add`, and `registry update --apply`
preserve the exact release-asset API URL as `verification.source`, for any
GitHub repository. Without that evidence, generated manifests retain the
official artifact-origin URL; they do not claim a published checksum exists.

Registry CI resolves the latest published stable TarLink release at the start
of each workflow run and uses that released binary for structural validation
and lifecycle materialization. The resolved version is run-local; neither
repository stores a maintained cross-repository commit or tag pin.

## Inspect and construct a candidate manifest

```text
tarlink registry inspect OWNER/REPO [--release TAG] [--asset NAME] [--json] [--refresh]
tarlink registry inspect https://github.com/OWNER/REPO/releases/download/TAG/ASSET
tarlink registry inspect https://host/absolute/path/artifact.ext [--json] [--refresh]
tarlink registry inspect apps/example/manifest.yaml
tarlink registry inspect ../tarlink-registry --json
tarlink registry add https://github.com/OWNER/REPO/releases/download/TAG/ASSET
tarlink registry add https://github.com/OWNER/REPO/releases/download/TAG/ASSET --non-interactive --json
```

Repository input may also be an exact `https://github.com/OWNER/REPO` URL.
Release and asset selection are explicit when ambiguous. `registry inspect`
downloads the selected official release asset through TarLink's existing
HTTPS-only, timeout- and size-bounded client, calculates exact SHA-256 and
SHA-512 values, and reports archive/AppImage facts without executing the
application. A direct release-asset URL additionally verifies that the exact
owner, repository, release tag, and asset name are present in GitHub metadata.
The locally calculated SHA-256 is the generated manifest digest. GitHub's
supported digest, when supplied, is compared as corroborating evidence;
absence is not a blocker.

An exact non-GitHub HTTPS artifact URL (absolute `https://host/path/artifact`
with no credentials, query, or fragment) downloads the exact bytes through the
same HTTPS-only, timeout- and size-bounded client, calculates SHA-256 and
SHA-512 from those bytes, and inspects the archive/AppImage structure
statically without executing anything. It performs no GitHub-metadata
verification, and it does not replace `registry validate`/`registry check`,
which remain the approval boundary.

`registry inspect` derives the expected target architecture from artifact
evidence only: the asset name's platform markers, cross-checked against the
artifact's own ELF header. It never uses the maintainer's host architecture.
When the asset name does not encode an architecture, AppImages are checked
against TarLink's supported targets (amd64/arm64); unresolved ambiguity is
reported as a `platform`/`ambiguous_platform` required maintainer input rather
than inherited from the host, and name/ELF contradictions surface
deterministically as `UNSUPPORTED_ARCH` evidence.

For archives, inspection detects content type from the bytes, safely extracts
once within the existing bounds, and ranks static executable and icon
candidates. ELF files are parsed with Go's static ELF reader to report
architecture, SONAME, `DT_NEEDED`, RPATH/RUNPATH, bundled transitive
dependencies, and unresolved SONAMEs in stable sorted JSON and human output.
The exact extracted artifact contents, rather than host libraries or package
databases, are the only source for bundled-library evidence. It never executes
application files. A local `manifest.yaml` is
parsed through the schema-v5 implementation and explained as a concise
checklist. A directory scan is local-only, lexical, does not follow symlinked
directories, and searches at most two levels for `manifest.yaml`; it does not
download artifacts or replace `registry check`. JSON is a stable summary with
one result per manifest.

`registry add` prints schema-v5 YAML for review by default. `--output PATH`
creates a new file and refuses to overwrite it, including with `--json`.
`--registry PATH` instead stages a new `apps/<id>/manifest.yaml` in an explicitly
selected local registry, after validating the complete proposed tree. Existing
applications are never overwritten. `--dry-run` previews without changing the
checkout; `--output` and `--registry` are mutually exclusive.

Use `--non-interactive --json` for agents. Unresolved decisions return
`status: needs-input`, stable field/reason codes, and exit 2 without writing.
Supply reviewed categories and bin-link policy with `--categories` and
`--create-bin-link`/`--no-create-bin-link`. Choose among inspected paths with
`--executable` and `--icon`; `--no-icon` explicitly omits desktop integration.
These choices cannot bypass platform, artifact, digest, or extraction blockers.
The interactive command asks for the same semantic decisions.

The official registry review remains the approval boundary. `registry inspect`
explains facts, `registry add` constructs a candidate, `registry validate`
authoritatively validates its structure, and `registry check` authoritatively
materializes artifacts through the lifecycle.

Metadata used by `registry inspect` and `registry add` is cached for 24 hours under
`$XDG_CACHE_HOME/tarlink/registry-research/discovery` (or the corresponding
`$HOME/.cache` location). `--refresh` bypasses discovery metadata but does not
turn the command into an updater. Explicit local edits never commit, publish,
execute application binaries, or automatically accept a release.

## Agent registry changes

Use `tarlink registry update --upstream` (optionally `-n 5` and `--json`) to refresh the
official catalog and check all declared application platforms/channels for
releases newer than their current registry heads. To prepare verified additions
in a local checkout, use `tarlink registry update --apply --registry <path>`,
starting with `--dry-run`. Neither mode commits or opens pull requests. See
[registry freshness](registry-freshness.md) for coverage, skips, and failure reporting.

Start from a clean registry task branch based on current `origin/main` and
record its starting SHA. The research backlog remains optional; adding an app
does not require a ledger entry.

```text
tarlink registry add OWNER/REPO --non-interactive --categories utilities \
  --registry ../tarlink-registry --dry-run --json
```

Review the resolved choices, then repeat without `--dry-run`. The JSON `edit`
object reports the path, action, whether a change is needed, and whether bytes
were written. A ready candidate is still unapproved until its registry PR
passes checks and merges.

Withdraw or restore an application with:

```text
tarlink registry disable <app> --registry ../tarlink-registry --dry-run --json
tarlink registry enable <app> --registry ../tarlink-registry --dry-run --json
```

Repeat without `--dry-run` to apply. Withdrawal sets `enabled: false`; it keeps
approved releases and runtime references, and does not uninstall anything.
Restoration sets `enabled: true`. Repeating the requested state is a no-op.
Edits preserve unrelated manifest bytes and comments. They lock the selected
registry directory, reject symlinked paths, validate a private staged tree,
and publish the completed file or new app directory atomically. Separate
agents should use separate Git worktrees; direct edits by other tools are not
coordinated by this lock.

From the TarLink checkout, validate against the recorded starting SHA:

```text
./scripts/check-registry.sh ../tarlink-registry --changed-from <starting-sha>
```

This wrapper snapshots both `apps/` and `runtimes/` from that exact commit and
runs full structural and changed-artifact lifecycle validation. It does not
execute application binaries. Commit only the intended manifest changes, open
a registry PR, and require its exact `structural` and `artifacts` checks before
merging. No human approval is mandatory; agents must verify the current PR head
and use `--match-head-commit` when merging. Follow the
[remote verification steps](../CONTRIBUTING.md#agent-pull-requests) afterward.

## Candidate tools are optional

[`registry-research/candidates.yaml`](../registry-research/candidates.yaml),
`tarlink registry candidates`, `tarlink registry blockers`, and
`./scripts/agent-context.sh` are advisory backlog tools for coordinated
research. They are not a prerequisite or evidence ledger for an ordinary new
manifest. Use them when maintaining the existing candidate backlog or
evaluating a proposed TarLink capability; do not create replacement provenance
ceremony.

The YAML ledger is authoritative. Generate local, grouped Markdown context with
`tarlink registry candidates --markdown`; it performs no network access and does
not update research state. Use `tarlink registry candidates --changed` as the
freshness gate, and reuse recorded evidence when an immutable release is
unchanged.

Disposable external comparison is separate from that ledger:

```text
tarlink registry candidates discover \
  --catalog quiver:https://github.com/tgeorgiadis/quiver-community-app-catalog \
  --registry /path/to/tarlink-registry --changed --output-dir discovery
```

Both sources must be explicit; discovery never fetches a registry implicitly.
Use a local Quiver directory to read catalog metadata from disk:

```text
tarlink registry candidates discover \
  --catalog quiver:/home/user/src/quiver-community-app-catalog \
  --registry ../tarlink-registry
```

The remote form resolves the catalog default branch through the GitHub API,
reads the six fixed metadata files at that commit, and records the exact
40-character commit in JSON. Local reports have an empty revision because a
working tree is not an immutable provenance claim. Exact provider/repository
matches use the supplied registry snapshot. Unmatched identities may require
bounded GitHub or GitLab lookups to resolve renamed repositories, including
when catalog files are local; failed lookups remain ambiguous. Results are
disposable research leads. Discovery never clones the catalog, downloads
application artifacts, thumbnails, or icons, executes binaries, or writes the
candidate ledger or registry. External URLs and metadata are untrusted and
cannot serve as approved installation inputs.

The default output is an aligned table. `--json` emits schema-version-1 JSON;
`--markdown` emits a Markdown table. These options and `--output-dir` are
mutually exclusive. Reports retain all registry IDs/releases and all eligible
preferred-format variants, with exact alternative filenames in JSON. AppImage
preference is presentation only. Architecture labels are inferred from
filenames, never verified ELF claims; `unknown` remains unverified.
An asset mixing supported and unsupported architecture labels is ambiguous
and is retained as evidence rather than a preferred artifact. Platform
selections without an explicit provider also remain ambiguous.
Catalog asset filters select literal, case-insensitive filename substrings.
When several catalog applications share a registry ID, discovery keeps all
matches and marks their application association ambiguous; a repository match
alone cannot identify which reviewed application each catalog row represents.

`new` means an eligible Linux lead has no resolved registry match.
`registered-same` requires the same exact release identifier in every match;
`release-diff` means at least one resolved match differs. Neither status
implies chronological order or an available upgrade. Missing release metadata
cannot establish equality. `no-linux` means there was insufficient Linux
artifact evidence; a generic ZIP filename alone is insufficient. `unsupported`
means Linux evidence existed but no artifact fits current formats and Linux
architectures. `ambiguous` means identity, selection, platform, or comparison
could not be resolved safely. Unresolved identity/selection takes precedence,
then no-linux, unsupported, and release comparison. Informational requirements
such as `original-game-data` do not block discovery; acquiring game data is
outside this command.

`--changed` emits only new, release-diff, unsupported, and ambiguous entries.
It compares with the supplied registry snapshot, not the previous workflow
run. Summary counts describe emitted entries after filtering and match the
report rows. Core JSON fields use empty strings for absent scalar metadata and
empty arrays for absent collections; optional evidence fields may be omitted.
The `changed` field records the selected view. Conflicting release selections
retain their identifiers in `catalog_releases` and leave `catalog_release`
empty. Reports contain no timestamps. Identical normalized inputs produce identical
JSON and Markdown.

`--output-dir` writes `discovery.json` and `discovery.md` from one normalized
result without repeating discovery. Use a fresh directory: existing report
targets are refused. Incomplete generation returns failure.

The manual/daily [discovery workflow](../.github/workflows/registry-candidate-discovery.yml)
uses read-only permissions, builds TarLink once, and uploads both reports as
`tarlink-candidate-discovery`. `workflow-revisions.txt` records the exact
TarLink and registry checkout commits; the JSON records the resolved catalog
commit. Parsing, comparison, and invalid/incomplete output fail the workflow;
unsupported and ambiguous leads remain report data. The workflow never opens
issues or PRs, commits changes, edits either repository, or mirrors artifacts.
There is no automatic promotion from disposable reports into the reviewed
[`candidates.yaml`](../registry-research/candidates.yaml) ledger or approved
registry metadata.

The exhaustive [CLI reference](../cli/README.md) is generated from the visible
Cobra hierarchy. Regenerate it with `./scripts/update-cli-readme.sh`;
canonical validation rejects a stale reference with that command in its error.

`registry icons` remains the separate bounded desktop-icon workflow:

```text
tarlink registry icons .
tarlink registry icons . --fix
```

It does not execute application binaries or widen the manifest icon contract.
Automatic application version updates, scheduled manifest mutation, and
registry-update bots remain outside this design.

## Update rules and scan health

A ready GitHub candidate from `registry add --non-interactive --json` can
include `suggested_upstream_yaml`. Review the repository, filename pattern
and platform against the official release. Combine reviewed platform patterns
under one app in `internal/freshness/approved-upstreams.yaml`. Suggestions
never authorize new sources or write rules. A platform selector restricts that
platform to the matching filename convention. An anchored
`asset-exclude-pattern` removes unwanted variants before selection. Ambiguous
matches still require review. Inspection checks the selected bytes.

Run `tarlink registry update --apply --registry . --dry-run --json` to review
`results[].health` and `summary.health`. Values are `ok`, `unchecked`,
`disabled`, `blocked` (HTTP 451), `review` (asset, nested archive or icon decision) and
`failed`. A release scan does not probe every pinned URL. Keep reports for
comparison across runs. Failed updates still return a nonzero exit status.
