# Manifest v5

Manifest v5 is the strict registry contract. Each application is one YAML
document at `apps/<id>/manifest.yaml`. Shared application, release, and
desktop facts are declared once. Platform availability is derived only from
the exact artifact keys in each retained release.

```yaml
schema: 5
id: <lowercase application id>
name: <display name>
summary: <short description>
homepage: <HTTPS URL>
categories: [utilities]
requirements: [original-game-data] # optional
enabled: true                  # optional application lifecycle toggle
release:
  current: <version>                # omit for the expanded multi-channel form
  archive: tar.gz                   # omit when archives differ by artifact
  verification:
    algorithm: sha256 | sha512
  releases:
    - version: <opaque filesystem-safe version>
      runtime:                          # optional exact execution dependency
        id: <runtime id>
        version: <exact runtime version>
      nested-archive:                # optional and release-specific
        path: <canonical relative path in outer output>
        archive: tar.gz | tar.xz | zip
      # Optional release-specific executable set. When present it replaces the
      # shared application declaration for this release only.
      executable:
        name: <optional logical command name>
        path: <canonical relative path>
        # or: paths: {linux-amd64: ..., linux-arm64: ...}
      # the list form is the sibling key executables:
      # executables: [...]
      artifacts:
        linux-amd64:
          url: <immutable HTTPS artifact URL>
          verification:
            digest: <lowercase hexadecimal digest>
            source: <official upstream HTTPS origin>
        linux-arm64:
          url: <immutable HTTPS artifact URL>
          verification:
            digest: <lowercase hexadecimal digest>
            source: <official upstream HTTPS origin>
application:
  executable:
    name: <optional logical command name>
    path: <canonical relative path>
    # or: paths: {linux-amd64: ..., linux-arm64: ...}
    create-bin-link: true
desktop:                               # omit when desktop integration is absent
  executable: <only when multiple logical executables exist>
  working-directory: application-root
  categories: [Development, Emulator, Game, Graphics, Utility]
  icon:
    path: <canonical relative bundled path>
    # or:
    url: <immutable HTTPS PNG or SVG URL>
    sha256: <lowercase SHA-256 digest>
```

Single-channel manifests use `release.current` and omit channel plumbing.
Multi-channel manifests retain `default-channel`, `channels`, and a
`channel` on every release entry. Release history remains
`current + releases`; retained releases are never inferred or sorted.
Runtime selection belongs to an exact application release because the
application release and exact runtime together form the tested TarLink-managed
execution closure. A release without `runtime` is self-contained; runtime
references are resolved from the same immutable registry snapshot as the
selected application release.

Only `linux-amd64` and `linux-arm64` are valid artifact and executable-path
keys. A missing key means that exact platform is unavailable. TarLink never
uses aliases, architecture substitution, fallback, placeholders, or
inheritance. A common `release.archive` is mutually exclusive with
per-artifact archives; when formats differ, every affected artifact declares
its archive explicitly. The same rule applies to the single shared
verification algorithm.

The exact URL, digest, and source remain attached to each artifact. The source
is required informational metadata and is not fetched at runtime. Nested
archives are release-specific. AppImages are opaque and cannot contain nested
archives or bundled icons.

The singular `application.executable` is the normal form. Use
`application.executables` only for genuinely multiple logical executables.
Exactly one of `path` and `paths` is allowed for each executable. Omitted
names use the safe filesystem basename; `create-bin-link` defaults to true,
except games and recompilations must state it explicitly. Desktop integration
is enabled by the presence of `desktop`; omit `icon` when there is no icon.
Icons are either bundled paths or immutable, HTTPS, SHA-256-verified PNG or
SVG bytes. Remote icons are limited to 4 MiB. PNGs must have a valid signature,
supported square hicolor dimensions, and are installed in the matching raster
directory. SVGs must be well-formed XML rooted in the SVG namespace and use
TarLink's restricted static-artwork subset; scripts, event handlers, foreign
or active elements, stylesheets, DTDs/custom entity declarations, and external
resource references are rejected. Only XML's predefined/numeric character
references are accepted; undefined entities fail parsing. Accepted SVG bytes are retained unchanged and
installed in `hicolor/scalable/apps`; desktop entries continue to reference the
themed icon name, not a filesystem path.

When an extracted archive has exactly one top-level entry and that entry is a
real directory, TarLink treats it as packaging and strips it. Executable paths
and bundled desktop icon paths are relative to that stripped application root,
mirroring `normalizedApplicationRoot` in `internal/install/install.go`.

A release entry may optionally declare its own `executable` or `executables`.
When present it is the exact executable set for that one release and replaces
the shared `application` declaration for that release; when absent the shared
declaration applies. There is no merging, fallback ordering, or effect on any
other release. This lets an application change its executable path (for example
when migrating packaging or renaming a binary) while retained releases keep
their original executable. Because the resolved package identity is per
release, an application that migrates packaging must declare the release-level
executable on the affected releases; otherwise the retained release's
fingerprint changes, re-materialization uses the new path, and the retained
release can no longer be materialized. The shared `application.executable` or
`application.executables` declaration remains required and applies to every
release that does not declare its own.

`enabled` is the application lifecycle toggle. An omitted value, or an
explicit `enabled: true`, keeps the application offered by the catalog. An
explicit `enabled: false` temporarily disables it: the application is not
offered by search or listing, cannot be installed, updated, or
freshness-checked, and the registry checker never materializes it.
Disabled applications remain ordinary, fully validated registry data and can
be re-enabled by setting the flag back. Installation state that already
exists for a disabled application remains manageable through uninstall and
rollback.

Schema v5 has no manifest-authored revision. TarLink derives a deterministic
resolved-package fingerprint from the selected release artifact and all
materialization and integration inputs. It excludes summaries, homepages,
registry categories, formatting, and informational verification sources, so
metadata-only edits do not trigger application updates.

Bounded input, one-document parsing, duplicate-key rejection, anchor/alias/
merge/tag rejection, HTTPS and path restrictions, exact digest validation,
archive limits, opaque AppImage handling, nested extraction limits, and
executable and desktop validation remain enforced. Schema v5 is a clean
pre-1.0 break; schema v4 is not parsed or migrated at runtime.

The canonical example is
[manifest-v5.example.yaml](../schema/manifest-v5.example.yaml).

## Additional portable formats

Top-level artifacts also accept `tar.bz2` and `tar.zst` with the same tar
path, link and extraction limits. Zstandard decoding is single-threaded with
a 128 MiB decoder memory limit. Nested archive formats are unchanged.

For a standalone Linux ELF64 executable, use `archive: elf` and one executable
with `path: elf` and an explicit command name. TarLink checks the target
machine and executable entry segment before staging. Bundled icons, nested
archives and AppImages disguised as standalone executables are rejected.
Older clients cannot parse these formats. Check client compatibility before
introducing them into a shared registry.
