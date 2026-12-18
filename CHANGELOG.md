# Changelog

<!-- markdownlint-disable-file MD013 MD024 -->

All notable changes to `azldev` are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [1.4.0] - 2026-12-18

### Added

- **Component tests**
  - **Native TMT reports.** `azldev component test -O json` reports TMT's exit
    code, the artifact directory, and any JUnit reports found, including when
    tests fail. azldev adds TMT's native JUnit reporter without replacing the
    plan's existing reporters and retains native results and logs for diagnosis.
    ([#396](https://github.com/microsoft/azure-linux-dev-tools/pull/396))
  - **Testing on an existing SSH guest.** Use `--provision connect` with
    `--guest`, `--user`, and `--key` to run a TMT plan on a disposable guest
    without building an image or starting a VM. Use a non-root account with
    passwordless `sudo`. Pass `--rpm` to test candidate packages, or omit it
    to let the plan manage package installation.
    ([#422](https://github.com/microsoft/azure-linux-dev-tools/pull/422))

### Changed

- **Component tests**
  - **Guest work directories and retained artifacts.** Virtual and SSH runs use
    a short, private path under `/var/tmp`, so the guest's SSH user no longer
    needs to recreate the host's project path. Available results are copied back
    on success or failure to `<project-work-dir>/tmt` by default, or to the
    host directory selected by `--work-dir`. Use `--keep-run-dir` to keep the
    host scratch directory for debugging. If copying fails, azldev preserves
    the original results and reports where to recover them.
    ([#491](https://github.com/microsoft/azure-linux-dev-tools/pull/491))
  - **Non-root SSH for virtual tests.** Virtual runs use the plan's non-root
    user, or `azureuser` if the plan omits the user or specifies `root`. Use
    `--user` to select a different non-root account with passwordless `sudo`.
    ([#489](https://github.com/microsoft/azure-linux-dev-tools/pull/489))
  - **Component test agent guidance.** The emitted `azldev-build-component`
    skill explains how to read JSON test results and retained artifacts, run
    tests on existing SSH guests, and choose non-root SSH accounts.
    ([#396](https://github.com/microsoft/azure-linux-dev-tools/pull/396),
    [#422](https://github.com/microsoft/azure-linux-dev-tools/pull/422),
    [#489](https://github.com/microsoft/azure-linux-dev-tools/pull/489),
    [#491](https://github.com/microsoft/azure-linux-dev-tools/pull/491))
- **Spec editing and overlays**
  - **Inherited overlay file discovery.** The overlay configuration reference
    and the emitted `azldev-overlays`, `azldev-comp-toml`, and
    `azldev-overlay-metadata` skills explain when inherited `overlay-files`
    patterns already cover a component. They also explain that an `overlays/`
    directory alone does not enable discovery, an explicit list replaces
    inherited patterns, and `overlay-files = []` disables them.
    ([#471](https://github.com/microsoft/azure-linux-dev-tools/pull/471))
  - **Patch registration and application.** The overlay reference and emitted
    `azldev-overlays` skill explain that `patch-add` registers a patch without
    adding application commands. They describe how to inspect the parsed `%prep`
    section, apply patches with mixed strip levels, and update application
    commands after `patch-remove`.
    ([#487](https://github.com/microsoft/azure-linux-dev-tools/pull/487))

### Fixed

- **Component tests**
  - **Virtual guest readiness.** The guest firewall now allows testcloud's
    readiness check in session mode, including after a hard reboot. The
    readiness endpoint is forwarded only to the host's loopback interface.
    ([#476](https://github.com/microsoft/azure-linux-dev-tools/pull/476))
  - **Custom TMT plugins.** Virtual runs load plugins from the caller's
    `TMT_PLUGINS` alongside azldev's testcloud plugin.
    ([#472](https://github.com/microsoft/azure-linux-dev-tools/pull/472))
  - **TMT installation retries.** Setting up the TMT environment retries
    transient pip failures while honoring the caller's pip configuration.
    ([#490](https://github.com/microsoft/azure-linux-dev-tools/pull/490))
- **Configuration**
  - **Resolved component configuration.** `azldev config dump` now shows
    inherited defaults, expanded overlay files, and components discovered
    through group spec globs. JSON output also includes lock data and rendered
    spec directories when available; TOML omits those runtime fields.
    ([#337](https://github.com/microsoft/azure-linux-dev-tools/pull/337))

## [1.3.0] - 2026-12-04

### Added

- **Components**
  - **Per-component lockless preview.** Select exact component names in
    `lockless-components.txt` beside the top-level `azldev.toml`, or add and
    refresh them with `azldev component make-lockless`. Listed components use
    generated upstream-commit configuration and committed rendered history;
    unlisted components continue to use lock files. Both modes can be processed
    together by render, source preparation, change detection, query, and build
    commands.
    ([#430](https://github.com/microsoft/azure-linux-dev-tools/pull/430))
  - **Committed dist-git extraction.** Use `azldev component dist-git-repo` to
    export a component's committed rendered files and history as a standalone
    dist-git repository. Lockless queries and builds use the same history with
    `rpmautospec`, so rendered changes must be committed before those commands run.
    ([#430](https://github.com/microsoft/azure-linux-dev-tools/pull/430))
- **Component tests**
  - **Component-scoped TMT metadata.** Opt components into TMT with
    `[components.<name>.tests.tmt]`, inherit shared settings from
    `[default-component-config.tests.tmt]`, and override the test kind,
    required capabilities, source, or plan per component.
    ([#451](https://github.com/microsoft/azure-linux-dev-tools/pull/451))

### Changed

- **Components**
  - **Lockless mode selection.** **Breaking change:** remove the global
    `--without-lockfile` flag. Add components to `lockless-components.txt` or
    run `azldev component make-lockless` instead. A missing or empty selection
    file keeps every component on the lock-file workflow.
    ([#430](https://github.com/microsoft/azure-linux-dev-tools/pull/430))

### Fixed

- **Components**
  - **Lockless release history.** Preserve `Release` formatting, autorelease
    changelog entries and dates, prerelease migration counters, and upstream
    autorelease offsets when rendering from committed history. Lockless
    comparisons now consistently use the component output committed at `HEAD`.
    ([#430](https://github.com/microsoft/azure-linux-dev-tools/pull/430))
  - **Lockless source integrity.** Validate build payloads against the committed
    `sources` manifest and rebuild archives modified by overlays instead of
    expecting their post-overlay hashes in lookaside storage.
    ([#430](https://github.com/microsoft/azure-linux-dev-tools/pull/430))

## [1.2.0] - 2026-12-03

### Added

- **Component builds**
  - **Isolated mock roots.** Use the global `--unique-mockroot` option to give
    each runner its own mock root and build components concurrently without
    sharing mutable mock state.
    ([#400](https://github.com/microsoft/azure-linux-dev-tools/pull/400))
- **Spec editing and overlays**
  - **Assigned patch numbers.** When the structural editor registers a `PatchN`
    tag for a `patch-add` overlay, azldev reports the assigned number and
    destination filename in the info log.
    ([#459](https://github.com/microsoft/azure-linux-dev-tools/pull/459))

### Changed

- **Spec editing and overlays**
  - **Structural editor is now the default.** Component workflows use the
    structural editor without additional options. **Breaking change:** the
    former `--spec-editor experimental` value is no longer accepted; replace it
    with `--spec-editor structural` or omit the flag. The legacy editor remains
    available with `--spec-editor legacy`, but is deprecated and prints a warning.
    ([#452](https://github.com/microsoft/azure-linux-dev-tools/pull/452))
  - **Repacked gzip archives.** An updated gzip compressor changes the bytes of
    gzip-compressed archives repacked by archive overlays. Their `source-files`
    entries with `origin.type = "overlay"` must have updated post-overlay hashes;
    otherwise, azldev reports a hash mismatch with the computed value to use.
    ([#455](https://github.com/microsoft/azure-linux-dev-tools/pull/455))
- **Images**
  - **KIWI version requirement.** Image builds require KIWI 11.0.0 or newer;
    upgrade older installations before building. Update existing KIWI runtime
    configuration files, including `kiwi-config-override`, to KIWI 11's mapping
    format. azldev does not upgrade KIWI or migrate its configuration.
    ([#394](https://github.com/microsoft/azure-linux-dev-tools/pull/394))

### Fixed

- **Spec editing and overlays**
  - **Patch tag placement.** `patch-add` overlays now group added `PatchN` tags
    with the spec's existing Patch tags.
    ([#366](https://github.com/microsoft/azure-linux-dev-tools/pull/366))
- **Images**
  - **Format overrides.** `azldev image boot` now honors `--format` when an
    explicit `--image-path` is provided, including paths whose filename
    extension does not identify the disk image's actual format.
    ([#377](https://github.com/microsoft/azure-linux-dev-tools/pull/377))
- **Components**
  - **Change detection.** Skip rendered-source comparisons for unchanged
    components while continuing to compare added, changed, and deleted components.
    ([#412](https://github.com/microsoft/azure-linux-dev-tools/pull/412))
  - **Repository paths through symlinks.** Resolve symlinked and dangling paths
    consistently when locating component history, change status, and lock files.
    ([#365](https://github.com/microsoft/azure-linux-dev-tools/pull/365))
  - **Upstream branch history.** Retain upstream branch entries when their
    resolved commits are equivalent.
    ([#401](https://github.com/microsoft/azure-linux-dev-tools/pull/401))
- **Component tests**
  - **Exact TMT plan selection.** Component tests now run only the named catalog
    plan instead of also matching plans whose names share its prefix.
    ([#445](https://github.com/microsoft/azure-linux-dev-tools/pull/445))
- **MCP**
  - **Progress reporting.** MCP tool requests now receive progress
    notifications when the client supplies a progress token; client-enforced
    deadlines still apply.
    ([#402](https://github.com/microsoft/azure-linux-dev-tools/pull/402))

## [1.1.0] - 2026-10-08

### Added

- **Selectable RPM spec editor.** Use the global `--spec-editor experimental`
  option to run component workflows with the structure-aware spec editor while
  the line-oriented `legacy` editor remains the default.
  ([#335](https://github.com/microsoft/azure-linux-dev-tools/pull/335))
- **Component metadata inspection.** Use `azldev component metadata` to list
  documentation metadata from component overlays and groups, filter it by
  category or upstream status, and emit table or JSON output.
  ([#279](https://github.com/microsoft/azure-linux-dev-tools/pull/279))
- **Focused RPM repository comparisons.** `azldev repo compare` can now report
  only versions missing from the right side, return summary counts, ignore
  historical right-side versions, and optionally compare checksums and sizes.
  Repository kinds selected on the left determine which right-side kinds are
  compared.
  ([#339](https://github.com/microsoft/azure-linux-dev-tools/pull/339))
- **VM SKU test fan-out.** Define reusable `[sku-groups]` and per-SKU metadata,
  then attach SKU groups to image test references for external orchestration
  across multiple Azure VM sizes and architectures.
  ([#357](https://github.com/microsoft/azure-linux-dev-tools/pull/357))
- **Extensible image properties.** Add free-form string metadata under
  `[images.<name>.properties]`, expose it in image listings, and pass it to
  pytest or LISA arguments through the `{properties}` JSON placeholder.
  ([#368](https://github.com/microsoft/azure-linux-dev-tools/pull/368))

### Changed

- **Optional `rpmdev-bumpspec` release updates.** Component build, render, and
  source-preparation workflows accept `--rpmdev-bumpspec` to preview
  transactional release updates for static release formats that the legacy
  calculator cannot handle.
  ([#349](https://github.com/microsoft/azure-linux-dev-tools/pull/349))

### Fixed

- **Safer structural spec editing.** The experimental editor no longer treats
  commented tag lines as active RPM tags, preserves legacy behavior for
  zero-value spec instances, and rolls back malformed visitor mutations even
  when the visitor also returns an error.
  ([#335](https://github.com/microsoft/azure-linux-dev-tools/pull/335),
  [#333](https://github.com/microsoft/azure-linux-dev-tools/pull/333))

## [1.0.0] - 2026-09-24

### Added

- **`--without-lockfile` preview mode.** Add a global `--without-lockfile`
  flag that opts in to a preview of tracking resolved upstream commits in
  generated component configuration instead of per-component lock files. The
  flag defaults to off; without it azldev's behavior, command set, and
  configuration handling are unchanged. The preview surface is not stable and
  may change.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Generated upstream commit configuration.** With `--without-lockfile`,
  record snapshot-selected upstream commits as normal layered TOML under
  `base/upstream-commits`. Generated pin files participate in standard
  configuration loading, merging, provenance tracking, and validation, and the
  project's `lock-dir` setting is accepted but ignored.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Upstream commit refresh command.** With `--without-lockfile`, `azldev
  component refresh-upstream-commit` resolves and records upstream commits. It
  supports check-only operation, removes obsolete pins for selected
  non-upstream components, and prunes orphaned generated files when all
  components are selected. Configuration is loaded permissively for this
  command so stale generated pins can be removed after a component is deleted
  or converted to another source type.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Component TMT tests.** Run configured TMT plans locally with `azldev
  component test`, using either a disposable QEMU VM or the local Azure Linux
  host. Tests can install locally built RPMs and run from cloned metadata or a
  rendered spec directory with `--from-spec`.
  ([#330](https://github.com/microsoft/azure-linux-dev-tools/pull/330),
  [#347](https://github.com/microsoft/azure-linux-dev-tools/pull/347))
- **RPM repository comparison.** Compare package inventories across two
  configured RPM repo sets with `azldev repo compare`, including multi-arch
  repositories and left- or right-only NEVRA differences.
  ([#338](https://github.com/microsoft/azure-linux-dev-tools/pull/338))
- **Generated agent provenance.** Record the generator version and installation
  mode once in `.azldev-generated.json`, keeping generated skill and instruction
  Markdown stable across version-only upgrades.
  ([#331](https://github.com/microsoft/azure-linux-dev-tools/pull/331))
- **Global concurrency control.** Add `--concurrency` as the shared base limit
  for parallel operations, with workload-specific scaling and a default based
  on the number of logical CPUs.
  ([#356](https://github.com/microsoft/azure-linux-dev-tools/pull/356))
- **Per-image architecture selection.** Add the optional
  `[images.<name>].architectures` field and enforce it when listing or building
  images, allowing definitions to exclude unsupported architectures.
  ([#346](https://github.com/microsoft/azure-linux-dev-tools/pull/346))

### Changed

- **Mode-specific component commands.** With `--without-lockfile`, `azldev
  component update`, `component history`, and `component query` are replaced by
  hidden no-op shims, and the lock-file-only `--skip-lock-validation` flag is
  not registered. All of them are unchanged in the default mode.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Configuration-based component change detection.** With
  `--without-lockfile`, `azldev component changed` loads each historical
  project configuration independently and compares normalized build inputs
  instead of stored fingerprints. It handles added and deleted components,
  resolves recursive includes and inherited defaults at each ref, compares
  local source and overlay content, and reports rendered `sources` changes
  separately.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Synthetic source history.** With `--without-lockfile`, synthetic dist-git
  history is built from configured upstream commit transitions and walks
  first-parent history to the repository root instead of relying on
  lock-recorded import commits.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Component workflow guidance.** Agent skills, instruction files, and MCP
  tools describe the workflow of the mode azldev runs in. The generated CLI
  reference continues to document the default mode; the preview mode is
  documented in the user guide.
  ([#323](https://github.com/microsoft/azure-linux-dev-tools/pull/323))
- **Test configuration cleanup.** Remove the legacy `test-suites` configuration
  shape in favor of `tests` and `test-groups`, and preserve pytest working
  directories as authored until runtime resolution.
  ([#350](https://github.com/microsoft/azure-linux-dev-tools/pull/350))

### Fixed

- **Custom source script paths.** Resolve scripts relative to the TOML file
  that declares them before component definitions are merged, while preserving
  portable script names in chroot execution and serialized output.
  ([#319](https://github.com/microsoft/azure-linux-dev-tools/pull/319))
- **Batch component updates.** Continue processing components after individual
  `component update -a` and `component refresh-upstream-commit -a` failures,
  then report all failures together.
  ([#359](https://github.com/microsoft/azure-linux-dev-tools/pull/359))
- **Inherited upstream source validation.** Accept commit-only component
  definitions that inherit their upstream source type from project or distro
  defaults, without recursively merging source back-references.
  ([#361](https://github.com/microsoft/azure-linux-dev-tools/pull/361))

## [0.4.0] - 2026-09-01

### Added

- **Overlay metadata agent guidance.** Add the emitted
  `azldev-overlay-metadata` skill for choosing overlay categories, upstream
  status, and provenance.
  ([#311](https://github.com/microsoft/azure-linux-dev-tools/pull/311))
- **Component configuration merging.** Allow repeated
  `[components.<name>]` definitions across configuration files to merge.
  Later non-empty fields override earlier values, while overlays are appended.
  ([#296](https://github.com/microsoft/azure-linux-dev-tools/pull/296))
- **Test configuration schema.** Add parse-only `[tests]` and `[test-groups]`
  declarations and test references from components and images.
  ([#229](https://github.com/microsoft/azure-linux-dev-tools/pull/229))
- **KIWI configuration overrides.** Add the distro-version
  `kiwi-config-override` field for passing an additional configuration file to
  KIWI image builds.
  ([#325](https://github.com/microsoft/azure-linux-dev-tools/pull/325))

### Changed

- **Component spec queries.** Query post-overlay specs from
  `rendered-specs-dir` in bulk through a shared mock chroot. Add `--arch`
  selection with `ExclusiveArch` and `ExcludeArch` enforcement and preserve
  successful results when individual specs fail. Run `azldev component render`
  before querying.
  ([#204](https://github.com/microsoft/azure-linux-dev-tools/pull/204))
- **ISO creation dependency.** Replace `genisoimage`/`cdrkit` with `xorriso`
  for creating cloud-init and other generated ISO images.
  ([#304](https://github.com/microsoft/azure-linux-dev-tools/pull/304))

### Fixed

- Reject test names that cannot safely be used as filesystem path components.
  ([#229](https://github.com/microsoft/azure-linux-dev-tools/pull/229))

## [0.3.0] - 2026-08-10

### Added

- **Agent skills and docs integration.** Add agent skill rendering core, add
  component/build/runtime skills, and expose skills through the docs agent.
  ([#287](https://github.com/microsoft/azure-linux-dev-tools/pull/287),
  [#295](https://github.com/microsoft/azure-linux-dev-tools/pull/295),
  [#305](https://github.com/microsoft/azure-linux-dev-tools/pull/305))
- **Archive overlay pipeline support.** Wire archive overlays into prep-sources
  with post-overlay hash tracking.
  ([#276](https://github.com/microsoft/azure-linux-dev-tools/pull/276))
- **Local image test execution.** Run LISA test suites locally via `azldev
  image test`.
  ([#292](https://github.com/microsoft/azure-linux-dev-tools/pull/292))
- **RPM provenance macros.** Add opt-in `%fedora_upstream_*` provenance
  macros. ([#290](https://github.com/microsoft/azure-linux-dev-tools/pull/290))

### Fixed

- **Dry-run defaults extraction.** Extract embedded defaults during dry runs.
  ([#278](https://github.com/microsoft/azure-linux-dev-tools/pull/278))
- **Deterministic archive directory copy.** Ensure archive dir is copied
  deterministically.
  ([#301](https://github.com/microsoft/azure-linux-dev-tools/pull/301))

## [0.2.0] - 2026-07-15

### Added

- **Component updates and reproducibility.** Render and update components from
  the CLI, inspect their history, and identify which components changed.
  Deterministic fingerprints, validated lock files, upstream staleness checks,
  and freshness-based skipping make updates repeatable and efficient.
- **Source preparation and overlays.** Prepare sources through the `mock` batch
  pipeline, download sources independently with `download-sources`, and
  customize specs and archives with section, subpackage, file, metadata, and
  per-file overlays.
- **Dist-git and release handling.** Generate synthetic git history, construct
  dist-git repositories from lock-file history, and choose between automatic,
  `%autorelease`, and static release calculation.
- **Package and repository tools.** Inspect package configuration with `azldev
  package list`, query RPM repositories with `azldev repo query`, and organize
  built RPMs and SRPMs into publish-channel-aware output directories.
- **Image testing.** Configure image capabilities and test suites, including
  pytest support and booting live ISO images.
- **Configuration and command-line experience.** Load user configuration from
  the XDG config directory, validate configuration and lock files, and provide
  actionable error hints, progress reporting, check-only modes, and improved
  component list output.
- **Developer tooling.** Generate reference documentation explicitly, audit
  tests with mutation testing, and use source and batch-processing utilities
  through the MCP server.

### Fixed

- **Source and overlay reliability.** Keep `source-files` and `sources` in sync,
  handle renamed URL sources, expand overlay paths after configuration
  resolution, skip `.git` when applying file overlays, and detect source
  identity drift.
- **Spec and release parsing.** Discover patches throughout a spec, recognize
  more `%autorelease` and section-header forms, preserve balanced conditionals,
  and avoid invalid release bumps.
- **Synthetic history and dist-git.** Support shallow clones, worktrees,
  submodules, merge commits, and uncommitted configuration changes when
  generating history and dist-git repositories.
- **Command-line behavior.** Honor quiet mode consistently, return empty JSON
  arrays instead of `null`, improve image and shallow-clone errors, and make
  error suggestions safe during concurrent operations.
- **Build and runtime behavior.** Allow source downloads as root, prioritize
  disks over ISO media when booting images, reduce license-check noise, and
  improve MCP server reliability.

## [0.1.0] - 2026-03-18

First tagged preview release of `azldev`, the developer CLI for the
[Azure Linux](https://github.com/microsoft/azurelinux) distro.

### Added

- **Project and metadata management.** Scaffold a project with `azldev project
  init` or `project new`, then parse, resolve, and query the TOML metadata
  (`azldev.toml`) that defines Azure Linux. Configuration merges built-in
  defaults with project and user-level (XDG) files, is fully validated, and is
  published as a JSON Schema via `azldev config generate-schema`.
- **Component inspection and locking.** List and inspect components with `azldev
  component list` and `component query`, and import new ones with `component
  add`. Deterministic component fingerprints and per-component lock files keep
  builds reproducible; `component update` refreshes them with `--check-only`,
  `--bump`, freshness-based skipping, a progress bar, and upstream-staleness
  detection. `component changed` and `component diff-sources` report what moved.
- **Source preparation and spec rendering.** `component prepare-sources` and
  `component render` produce build-ready sources and specs through a
  `mock`-based batch pipeline, synthesizing the git history that `rpmautospec`
  needs and constructing dist-git from lock-file history. A rich overlay system
  (spec search/replace, prepend/append lines, remove section or subpackage, file
  and source replacement, per-file overlay files, and inline metadata)
  customizes specs, with explicit release-calculation modes (`autorelease`,
  `static`, and automatic). Source archives are fetched from lookaside caches.
- **Local package and image builds.** Build individual packages with `mock`
  using `component build`, emitting RPMs and SRPMs into structured,
  publish-channel-aware output directories. `azldev image` builds, customizes,
  injects files into, boots, and runs LISA tests against Azure Linux images on a
  local QEMU VM.
- **Package and repository queries.** Inspect binary package configuration with
  `azldev package list` (including `--rpm-file`, debug-package synthesis, and
  separate package/component group columns), and inspect or manage RPM
  repositories with `azldev repo query`, backed by repo resources and repo-set
  templates.
- **Command-line experience.** Shell completions for bash, zsh, fish, and
  PowerShell; actionable hints on errors; global `--quiet`, `--verbose`, and
  `--dry-run` flags with `table`, `json`, `csv`, and `markdown` output formats;
  an embedded MCP server (`azldev advanced mcp`); and auto-generated CLI
  reference documentation.
