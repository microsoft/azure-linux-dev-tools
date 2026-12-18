# Tests and Test Groups

The `[tests]` and `[test-groups]` sections declare framework-agnostic test
metadata that components and images can target by name. Each test entry
binds a single test (a pytest run, a LISA case, a TMT plan, or an Azure
DevOps pipeline) to a named identifier; each group entry bundles tests (and
named references) under one name so callers can reference a curated set
without enumerating every member.

## Test Definition

Each entry under `[tests.<name>]` describes one configuration of one
runner. Framework-specific options live in a typed subtable
(`pytest`, `lisa`, `tmt`). azldev validates the fields it consumes for local
execution; other framework-specific fields are passed through so frameworks
can evolve independently.

| Field | TOML Key | Type | Required | Description |
|-------|----------|------|----------|-------------|
| Type | `type` | string | Yes | Test framework: `pytest`, `lisa`, `tmt`, or `ado_pipeline` |
| Description | `description` | string | No | Human-readable description |
| Kind | `kind` | string | No | Test kind hint: `functional` or `performance` |
| Long running | `long-running` | boolean | No | Hints that this test may run for hours |
| Metrics enabled | `metrics-enabled` | boolean | No | Hints to the test execution environment/validation service whether metrics from this test should be collected and stored |
| Required capabilities | `required-capabilities` | string array | No | Capability tokens the image must declare for this test to be applicable |
| Lisa | `lisa` | table | When `type = "lisa"` | LISA-specific configuration (see [LISA fields](#lisa-fields)) |
| Tmt | `tmt` | table | When `type = "tmt"` | TMT plan configuration (see [TMT fields](#tmt-fields)) |
| Pytest | `pytest` | table | When `type = "pytest"` | pytest-specific configuration (see [Pytest fields](#pytest-fields)) |
| ADO pipeline | `ado-pipeline` | table | No | Only for `type = "ado_pipeline"`: pipeline repository ref and/or commit (see [Azure DevOps pipeline tests](#azure-devops-pipeline-tests)) |

Exactly one framework subtable must be present, and it must match `type`; the
other two must be absent (the loader rejects a missing or mismatched subtable).
An `ado_pipeline` test is the exception: it takes no `pytest`, `lisa`, or `tmt`
subtable, only an optional `ado-pipeline` subtable (see
[Azure DevOps pipeline tests](#azure-devops-pipeline-tests)).

### Azure DevOps Pipeline Tests

A `type = "ado_pipeline"` test is metadata-only: external orchestration runs
it by queuing an Azure DevOps pipeline, which it selects by the test's name.
`azldev image test` cannot run it locally.

The optional `[tests.<name>.ado-pipeline]` subtable requests which revision of
the pipeline's repository to run. The orchestrator decides whether to honor it
(for example, only refs on its allow-list), and uses its own configured ref
when the subtable is omitted.

| Field | TOML Key | Type | Description |
|-------|----------|------|-------------|
| Ref | `ref` | string | Branch or tag to run, as a full `refs/heads/` or `refs/tags/` ref. Without `commit`, the pipeline runs the ref's latest commit. |
| Commit | `commit` | string | Full 40-character hex commit SHA to run. |

```toml
[tests.image-smoke]
type                  = "ado_pipeline"
description           = "Image smoke validation run by an Azure DevOps pipeline"
kind                  = "functional"
required-capabilities = ["machine-bootable"]

[tests.image-smoke.ado-pipeline]
ref = "refs/heads/main"
```

### LISA Fields

The `[tests.<name>.lisa]` subtable is mostly opaque to azldev, but it
recognizes a few keys used to select LISA test cases and, optionally, to
run the test locally via `azldev image test` (booting the image in a QEMU
VM).

| Field | TOML Key | Type | Description |
|-------|----------|------|-------------|
| Source | `source` | table (`git-url`, `ref`) | Git source for the LISA framework. Required for local execution; `ref` must be a full 40-character hex commit SHA. Tests without a `source` are metadata-only and must be run through external LISA orchestration. |
| Criteria | `criteria` | table or array of tables | One or more LISA criteria blocks (`name`, `area`, `category`, `priority`, `tags`) used to select test cases. |
| Name | `name` | string | Shorthand for a single criteria with a `name` filter. |
| Testcase name | `testcase-name` | string | Shorthand for a single criteria matching one test case by name. |
| Testcase names | `testcase-names` | string array | Shorthand for a single criteria matching multiple test cases by name (joined as an OR). |
| Pip pre-install | `pip-pre-install` | string array | Pip packages to install before the framework (for overriding version pins); used only for local execution. |
| Pip extras | `pip-extras` | string array | Pip extras to install from the LISA framework package; used only for local execution. |
| Extra args | `extra-args` | string array | Additional arguments passed to LISA. Supports `{image-path}`, `{image-name}`, `{capabilities}`, `{properties}` placeholders; used only for local execution. |

At least one of `criteria`, `name`, `testcase-name`, or `testcase-names` is
required.

### TMT Fields

The `[tests.<name>.tmt]` subtable identifies an upstream TMT plan. It is also
used by [`azldev component test`](../cli/azldev_component_test.md) to run the
mapped plan locally in a QEMU VM. Local execution clones the source at the
configured commit, provisions the supplied image with TMT/testcloud, and
installs the RPMs passed through `--rpm` before the plan runs.

| Field | TOML Key | Type | Description |
|-------|----------|------|-------------|
| Source | `source` | table (`git-url`, `ref`) | Git repository containing the plan. Optional; when omitted, the test source must instead be supplied directly with `--source-dir`. When present, `ref` must be a full 40-character hex commit SHA. |
| Plan | `plan` | string | Absolute TMT plan name to run, matched exactly: azldev anchors it before passing it to tmt, which otherwise treats plan names as regular expressions (so `/plans/tests` would also select `/plans/tests-10m`). Optional; when omitted, tmt discovers and runs every enabled plan it finds (see [TMT Tests & fmf Metadata](../../explanation/tmt-tests.md)). `--provision virtual` always requires an explicit plan (via this field or `--plan`), since hardware export is resolved per-plan. |

For example, define a plan as follows:

```toml
[tests.example-tmt]
type = "tmt"

[tests.example-tmt.tmt]
source = { git-url = "https://example.test/tests.git", ref = "0123456789012345678901234567890123456789" }
plan = "/plans/example"
```

After associating `example-tmt` with a component, run it locally with
`azldev component test <component> --image-path <image.qcow2> --rpm <package.rpm>`.

### Dist-git TMT Tests

The legacy top-level `[tmt.dist-git]` section is a separate, explicit list for
dist-git discovery. Listing a component here does not declare a
[component TMT test](#component-tmt-tests). Listed components need no `[tests.<name>]` entry: the test
source is the component's prepared sources (see
[`azldev component prepare-sources`](../cli/azldev_component_prepare-sources.md)),
and consumers read the list from `azldev config dump`.

```toml
[tmt.dist-git]
enabled-components = ["bash", "util-linux"]
```

| Field | TOML Key | Type | Description |
|-------|----------|------|-------------|
| Enabled components | `enabled-components` | string array | Names of defined components. Entries must be unique across all config files; an undefined component is an error. |

### Pytest Fields

The `[tests.<name>.pytest]` subtable configures a pytest run. azldev validates
and consumes these fields: it creates (or reuses) a Python virtual environment,
optionally installs dependencies, and invokes `python -m pytest` with the
configured arguments.

| Field | TOML Key | Type | Required | Description |
|-------|----------|------|----------|-------------|
| Working directory | `working-dir` | string | Yes | Directory used as pytest's CWD. Must be a non-empty string. Relative paths are resolved against the config file's directory. |
| Test paths | `test-paths` | string array | Yes | Test file paths or directories passed to pytest as positional arguments. Must be a non-empty list of non-empty strings. Each entry is glob-expanded (including recursive `**`) relative to `working-dir`. Patterns that match nothing are passed through unchanged so pytest reports the failure. |
| Extra args | `extra-args` | string array | No | Additional arguments passed to pytest verbatim, after placeholder substitution (see [Placeholders](#placeholders)). |
| Install mode | `install` | string | No | How dependencies are installed into the venv. One of `pyproject`, `requirements`, or `none` (default). |

#### Install modes

| Mode | Behavior |
|------|----------|
| `pyproject` | Installs the project at `working-dir` in editable mode (`pip install -e <working-dir>`). Errors if `pyproject.toml` is not present. |
| `requirements` | Installs from `<working-dir>/requirements.txt`. Errors if the file is not present. |
| `none` (default) | Skips dependency installation entirely. The venv must already contain pytest and its dependencies (pytest is invoked as the venv interpreter's `-m pytest`, not from `PATH`). |

`--junit-xml` output requested via `azldev image test --junit-xml <path>` is
appended automatically; do not add it to `extra-args`. Relative `--junit-xml`
paths are resolved against the user's current working directory (not
`working-dir`).

#### Placeholders

The following placeholders may appear in pytest and LISA `extra-args` and are
substituted at run time. They are **not** substituted in `test-paths`.

| Placeholder | Substitution |
|-------------|--------------|
| `{image-path}` | Absolute path to the image artifact under test |
| `{image-name}` | Name of the image being tested |
| `{capabilities}` | Comma-separated names of enabled boolean capabilities |
| `{properties}` | JSON object containing the image's string properties |

## Test Group

Each entry under `[test-groups.<name>]` names an ordered list of test
references that callers can target as a single unit.

| Field | TOML Key | Type | Required | Description |
|-------|----------|------|----------|-------------|
| Description | `description` | string | No | Human-readable description |
| Tests | `tests` | array of [TestRef](#test-reference) | No | Ordered members of the group (name refs only) |

## Test Reference

`TestRef` is an inline table with exactly one of `name` or `group`:

| Field | TOML Key | Type | Description |
|-------|----------|------|-------------|
| Name | `name` | string | References a `[tests.<name>]` entry |
| Group | `group` | string | References a `[test-groups.<name>]` entry |
| SKU groups | `sku-groups` | string array | **Image test references only.** References one or more [`[sku-groups.<name>]`](#sku-groups) entries; external orchestration fans the referenced test or group out once per Azure VM size across every listed SKU group. Entries must be unique. Rejected on component tests and on `[test-groups]` members. |

## Referencing from Components and Images

Components and images both expose a `tests` subtable that holds a list
of `TestRef`s:

```toml
[components.kernel.tests]
tests = [{ group = "kernel-bvt" }, { name = "kdump-smoke" }]

[images.vm-base.tests]
tests = [{ group = "bvt" }]
```

An **image** reference may additionally carry `sku-groups` to fan the test or
group out across the VM sizes of one or more [SKU groups](#sku-groups):

```toml
[images.marketplace-gen2.tests]
tests = [{ group = "multi-sku-tests", sku-groups = ["multi-sku-amd64", "multi-sku-arm64"] }]
```

`sku-groups` is only valid on image test references; it is rejected on component
tests and on `[test-groups]` members.

### Component TMT Tests

Declare `[components.<name>.tests.tmt]` to opt a source component into TMT.
An empty table is enough. The resolver appends a test named `<name>` after
the component's catalog references; no `[tests.<name>]` definition is needed.
For example, Azure Linux sets shared defaults and opts in individual packages:

```toml
[default-component-config.tests.tmt]
kind = "functional"
required-capabilities = ["machine-bootable"]

[components.bash.tests.tmt]
[components.hostname.tests.tmt]
[components.selinux-policy.tests.tmt]
[components.util-linux.tests.tmt]
```

The defaults alone do not opt in any component. Here the resolved test `bash`
is functional and requires a machine-bootable image. A component can override
`kind` or replace `required-capabilities` (`[]` clears the inherited list).

Without a `source`, pass the component's prepared directory containing the fmf
tree to `azldev component test` with `--source-dir`. With `--provision local`,
omit `plan` to run all enabled plans, or set `plan` to one absolute plan name
to run only that plan. `--provision virtual` requires a plan name.

To use plans from another repository instead, set `source` to its Git URL and
full commit SHA. Azure Linux's `systemd` declaration overrides both the source
and the plan:

```toml
[components.systemd.tests.tmt]
source = { git-url = "https://src.fedoraproject.org/tests/systemd.git", ref = "531c815646006b8503e547f2da10862426d1d5b4" }
plan = "/plans/ci"
```

The source pin fixes the plan revision, not the refs in its `discover` steps.
A plan can still fetch external tests, even with `--source-dir`; check those
refs separately when a run must be reproducible.

## SKU Groups

`[sku-groups.<name>]` defines a named list of Azure VM sizes used to fan out an
image's tests across multiple SKUs. External test orchestration runs the
referenced test (or test group) once per VM size. SKU groups are referenced only
from **image** test references via the [`sku-groups`](#test-reference) field.

| Field | TOML Key | Type | Required | Description |
|-------|----------|------|----------|-------------|
| Description | `description` | string | No | Human-readable description |
| Arch | `arch` | string | Yes | CPU architecture of every VM size in the group; one of `amd64` or `arm64`. These map to the image [`architectures`](images.md) values `x86_64` and `aarch64` respectively (SKU groups use the Azure/Go `GOARCH` tokens, images use the kernel `uname` names). azldev rejects a SKU group whose arch is not supported by an **arch-restricted** image that references it. |
| VM sizes | `vm-sizes` | string array | Yes | Azure VM size names (e.g. `Standard_D4s_v5`). Must be non-empty with no duplicate entries. |

SKU group names must be unique across all config files; a duplicate name is an
error.

```toml
[sku-groups.multi-sku-amd64]
description = "x86-64 VM sizes for multi-SKU coverage"
arch = "amd64"
vm-sizes = ["Standard_D4s_v5", "Standard_L8s_v3"]
```

> **Note:** A `sku-groups` entry cannot be mapped to arbitrary LISA tests. LISA tests
> declare their own requirements (CPU count, memory, features such as NVMe, etc.)
> and LISA skips a test when the SKU it runs on does not satisfy those
> requirements. Fanning a normal test out across a SKU group therefore just
> produces skips on SKUs that do not match. SKU mapping is only meaningful for
> the special case of multi-SKU performance tests, which are written to run
> across the SKUs in a group and report per-SKU results.

## VM SKUs

`[vm-skus.<vm-size>]` carries free-form per-VM-size metadata consumed by external
test orchestration to resolve test parameters; azldev does not interpret the
values. Each VM size may be defined only once across all config files.

```toml
[vm-skus.Standard_D4s_v5]
vcpus = 4
```

## Example

```toml
[tests.bvt-ssh]
type        = "pytest"
description = "Basic SSH boot verification"
kind        = "functional"
required-capabilities = ["ssh"]
pytest = { working-dir = "tests/bvt", test-paths = ["test_ssh.py"] }

[tests.kdump-smoke]
type        = "lisa"
description = "Smoke test for kdump"
lisa        = { testcase-name = "kdump_smoke" }

[tests.kdump-smoke-local]
type        = "lisa"
description = "Smoke test for kdump (runs locally via 'azldev image test')"
lisa.source = { git-url = "https://github.com/microsoft/lisa.git", ref = "0123456789012345678901234567890123456789" }
lisa.testcase-names = ["kdump_smoke"]

[test-groups.bvt]
description = "Build verification tests"
tests = [
  { name  = "bvt-ssh" },
  { name  = "kdump-smoke" },
]
```

## Migrating from `[test-suites]`

The legacy `[test-suites]` section and the `tests.test-suites` image references
have been removed. Existing configuration must be migrated to the `[tests]` /
`[test-groups]` shape described above. Section renames are mechanical, but the
new `[tests.NAME.pytest]` validation is stricter than legacy `[test-suites]` —
see [Pytest field requirements](#pytest-field-requirements) below.

### Section and reference renames

| Legacy | Replacement |
|--------|-------------|
| `[test-suites.NAME]` | `[tests.NAME]` |
| `[test-suites.NAME.pytest]` | `[tests.NAME.pytest]` |
| `[test-suites.NAME.lisa]` | `[tests.NAME.lisa]` |
| `[images.NAME.tests]` `test-suites = [{ name = "x" }]` | `[images.NAME.tests]` `tests = [{ name = "x" }]` |

### Pytest field requirements

The pytest keys keep the same names, but `[tests.NAME.pytest]` validation is
stricter than legacy `[test-suites]`: `working-dir` and `test-paths` are now
**required** and must be non-empty. Legacy suites that omitted `test-paths`, or
that relied on `install = "none"` without a `working-dir`, must add these fields
when migrating — renaming the section alone is not enough.

| Field | Legacy `[test-suites]` | New `[tests]` |
|-------|------------------------|---------------|
| `working-dir` | Optional (required only for `install = "pyproject"`/`"requirements"`) | **Required** (non-empty string) |
| `test-paths` | Optional | **Required** (non-empty list of non-empty strings) |
| `extra-args`, `install` | Optional | Optional (unchanged) |

### LISA field changes

The LISA subtable changed how the framework source and test cases are
expressed:

| Legacy (`[test-suites.NAME.lisa]`) | Replacement (`[tests.NAME.lisa]`) |
|------------------------------------|-----------------------------------|
| `[...lisa.framework]` table (`git-url`, `ref`) | `source = { git-url, ref }` (or a `[...lisa.source]` subtable) |
| `test-cases = ["a", "b"]` | `testcase-names = ["a", "b"]` (or `testcase-name`, `name`, or a `criteria` block — see [LISA fields](#lisa-fields)) |
| `pip-pre-install`, `pip-extras`, `extra-args` | unchanged |

### Before and after

```toml
# Before (removed):
[test-suites.smoke]
type = "pytest"
[test-suites.smoke.pytest]
working-dir = "tests/smoke"
test-paths = ["cases/test_*.py"]

[test-suites.vm-integration]
type = "lisa"
[test-suites.vm-integration.lisa]
test-cases = ["verify_grub"]
[test-suites.vm-integration.lisa.framework]
git-url = "https://github.com/microsoft/lisa.git"
ref = "0123456789012345678901234567890123456789"

[images.vm-base.tests]
test-suites = [{ name = "smoke" }, { name = "vm-integration" }]
```

```toml
# After:
[tests.smoke]
type = "pytest"
[tests.smoke.pytest]
working-dir = "tests/smoke"
test-paths = ["cases/test_*.py"]

[tests.vm-integration]
type = "lisa"
[tests.vm-integration.lisa]
testcase-names = ["verify_grub"]
[tests.vm-integration.lisa.source]
git-url = "https://github.com/microsoft/lisa.git"
ref = "0123456789012345678901234567890123456789"

[images.vm-base.tests]
tests = [{ name = "smoke" }, { name = "vm-integration" }]
```

## Related Resources

- [Components](components.md#component-tests) — per-component `tests` field
- [Images](images.md#image-tests) — per-image `tests` field
- [Config File Structure](config-file.md) — top-level config layout
