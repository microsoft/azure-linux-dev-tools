# TMT Tests & fmf Metadata

This page explains how [TMT](https://tmt.readthedocs.io/) (Test Management Tool)
and its [fmf](https://fmf.readthedocs.io/) (Flexible Metadata Format) backing
store fit into azldev: what the metadata looks like, how azldev pins and runs a
plan, and — most importantly — the different ways plans and tests can be laid out
across repositories.

For field-level reference documentation, see:

- [Tests — TMT Fields](../reference/config/tests.md#tmt-fields) — the
  `[tests.<name>.tmt]` subtable (`source`, `plan`)
- [Components](../reference/config/components.md) — associating tests with a
  component via `tests.tests`

## Why?

Azure Linux wants to run the same functional test suites that Fedora and CentOS
Stream already maintain for a package, rather than re-authoring equivalents. Those
suites are written for TMT and described with fmf metadata. azldev therefore needs
to:

- **pin** an exact upstream metadata revision, so a rerun uses the same plan and
  tests instead of a moving branch head;
- **map** a plan to a component, so `azldev component test <component>` knows what
  to run; and
- **run** the plan against a freshly built Azure Linux image with the
  candidate RPMs installed.

Azure Linux 4.0 declares tests alongside their components. For example,
`base/comps/azurelinux-repos/azurelinux-repos.comp.toml` contains:

```toml
[components.azurelinux-repos]
spec = { type = "local", path = "azurelinux-repos.spec" }
render.skip-file-filter = true
tests.tests = [{ name = "azurelinux-repos" }]

[tests.azurelinux-repos]
type = "tmt"
description = "Repository configuration and package access tests"
kind = "functional"
tmt.plan = "/tests/plans"
```

Named catalog tests can also be declared in shared configuration.

## Concepts

### fmf (Flexible Metadata Format)

fmf is a plain-text metadata store: YAML-ish `*.fmf` files arranged in a
directory tree, rooted at a `.fmf/` directory (which contains a `version` file).
fmf gives every node an identifier derived from its path, and supports
inheritance — a child node inherits and can override keys from its parents. TMT
reads fmf to discover **tests**, **plans**, and **stories**.

A typical dist-git / test repo layout:

```
.fmf/
  version                # marks the fmf root ("1")
plans/
  all.fmf                # a plan: discover + provision + prepare + execute + report
  ci.fmf
tests/
  smoke/
    main.fmf             # a test: what to run, its duration, requires, etc.
    test.sh
```

### Test

A **test** is a single checkable unit. Its fmf node declares how to run it
(`test:`), plus metadata like `duration:`, `require:`, `tag:`, `tier:`. Tests are
what actually execute on the guest.

### Plan

A **plan** is the orchestration. Its fmf node wires together the TMT *steps*:

| Step | Purpose |
|------|---------|
| `discover` | Which tests to run and **where they come from** |
| `provision` | Where to run (guest/VM/container) |
| `prepare` | Setup before tests (install packages, run scripts) |
| `execute` | Run the discovered tests |
| `report` | Emit results |
| `finish` | Teardown |

The `discover` step is the pivotal one for layout: it decides whether tests are
read from the same repo as the plan, from a different repo, or extracted from the
packaged source tarball.

## Installing TMT

azldev installs TMT in `<work-dir>/tmt/venv` using your normal pip
configuration. To choose a package index, configure `pip.conf` or set
`PIP_INDEX_URL` before running azldev. pip also honors `PIP_EXTRA_INDEX_URL`
and `PIP_CONFIG_FILE`.

## How azldev pins and runs a plan

An entry in the catalog names one plan and the repo it lives in:

```toml
[tests.tmt-hostname-all]
type = "tmt"
description = "Hostname upstream functional plan"
kind = "functional"
required-capabilities = ["machine-bootable"]
[tests.tmt-hostname-all.tmt]
source = { git-url = "https://src.fedoraproject.org/tests/hostname.git", ref = "4aab6d5718c252dcf6fc7fe975c8caaa10b5acf9" }
plan = "/plans/all"
```

- **`source`** pins the repository that holds the **plan**. azldev clones this
  repo at `ref` (a full 40-char commit SHA) and treats it as the fmf/plan root.
- **`plan`** is the absolute fmf plan name to run (e.g. `/plans/all`). azldev
  matches it exactly. tmt itself treats plan names as regular expressions, so
  without anchoring `/plans/tests` would also select a sibling `/plans/tests-10m`.

**Both are optional.** When a component has no catalog entry at all (common for
packages whose upstream dist-git already ships `plans/`/`tests/`), `azldev
component test` still needs a test source to run: pass `--source-dir` pointed
at a local fmf tree (see below). Without a catalog entry **and** without
`--source-dir`, the command fails outright — there is no implicit default
source to fall back to. When `plan` is omitted **and `--provision local` or `connect` is
used**, tmt discovers and runs every enabled plan it finds — the same default
Fedora's own Testing Farm uses (`tmt plan ls --filter enabled:true`, not a fixed
name) — instead of guessing one. `--provision virtual` (the default) always
requires an explicit plan (via `tmt.plan` or `--plan`), since hardware export —
used to build the VM — is resolved per-plan.
Pass `--plan` to pin a specific plan at the CLI, overriding a catalog entry's
`plan` when both are given.

At runtime [`azldev component test`](../reference/cli/azldev_component_test.md)
either clones `source@ref`, or (with `--source-dir`) runs straight from a local
fmf tree instead — the output of either `azldev component render` (with
`render.skip-file-filter = true`) or `azldev component prepare-sources`. Either
way, it uses TMT's virtual (QEMU/testcloud), local, or connect (SSH)
provisioner, installs any candidate RPMs passed via `--rpm`, and executes
the selected plan(s). **The plan's own `discover` step then decides where the
tests come from** — azldev does not model that; it only pins (or locally
materializes) the plan's repo.

There are two useful `--source-dir` shapes:

- **Rendered Azure Linux specs.** After rendering the component
  with `render.skip-file-filter = true`, point directly at the component's
  rendered spec directory. For Azure Linux 4.0, the
  `azurelinux-repos` example is:

  ```sh
  azldev component test azurelinux-repos \
    --source-dir specs/a/azurelinux-repos \
    --plan /tests/plans --image-path IMAGE.qcow2 --rpm CANDIDATE.rpm
  ```

- **Prepared Fedora dist-git.** Prepare the selected component into a bounded
  working directory, then run TMT from that output:

  ```sh
  azldev comp prepare-sources -p which -o DIR
  azldev component test which --source-dir DIR --plan /plans/ci \
    --image-path IMAGE.qcow2 --rpm CANDIDATE.rpm
  ```

In both cases `--source-dir` replaces azldev's catalog-source clone. It does
not replace URLs or repositories named by the plan's own `discover` step.

### Guest firewall setup

Virtual runs configure firewalld in the disposable guest without disabling it
or changing the base image or host firewall. For cloud-init guests, azldev allows
SSH and, with session-mode networking, guest TCP port 10022. The pinned
testcloud 0.13.0 uses that separate HTTP endpoint to check readiness before SSH;
its QEMU forward listens only on the host's loopback address (`127.0.0.1`).
System-mode networking does not need the readiness-port allowance.

The SSH allowance is runtime-only. The session-mode readiness rule is saved
in the disposable guest before azldev opens the runtime port. This way, azldev
does not open the runtime port if saving the rule fails, and firewalld restores
a saved rule after a hard reboot. If `firewall-cmd` is absent or
firewalld reports that it is not running, setup logs the condition and skips the
rules without starting the firewall. Other state-query failures and failed rule
updates produce errors in the guest's cloud-init output.

### One mapping per package

A package may have zero or one TMT mapping in metadata: either dist-git or
external, not both. Inline declarations and catalog references (including group
members) count together after inheritance. Multiple external mappings are also
rejected, even if they use the same repository. One mapping may still run many
FMF plans and tests. Other test frameworks are unaffected.

### SSH work directories for virtual and connect runs

TMT copies its run directory to the **same absolute path** on the guest as
the SSH user. That user must be able to create and write the path there.
`--become` does not elevate this transfer. Azldev automatically creates a
short, private run directory under `/var/tmp`, so a checkout under `/home`
works without `--work-dir`. An explicit `--work-dir` selects only the host
location for the reusable Python environment and retained artifacts.

### Developer runs without a mapping

Virtual provisioning connects over SSH even though QEMU runs locally.
Azldev preserves a plan's non-root `user`, but uses `azureuser` when the plan
omits it or selects `root`. Override the account
with `--user <non-root-user>`. The account must be available after provisioning
and support passwordless sudo. Cloud-init can create it during boot. Tests and
package installation still run with `--become`.

Azldev disables password SSH authentication and sets `disable_root: true` in
cloud-init. The Azure Linux 4.0 cloud image used in the virtual smoke test
keeps root SSH disabled. Other images can behave differently because testcloud
also edits `PermitRootLogin` in the guest's main SSH server configuration.

A developer can clone a test repository manually and run a plan without adding
any package test mapping. For example, from a configured distro project with a
`hostname` component:

```sh
git clone https://src.fedoraproject.org/tests/hostname.git ./manual-hostname-tests
azldev component test hostname \
  --source-dir "$PWD/manual-hostname-tests" \
  --plan /plans/all \
  --image-path /absolute/path/to/azurelinux.qcow2 \
  --rpm /absolute/path/to/hostname.rpm
```

Use a plan that exists in the cloned FMF tree. `--source-dir` supplies the tree
directly, so azldev does not clone a catalog source. `--plan` selects the plan
even when the package has no mapping, and overrides the mapped plan when one
exists. Keep the source tree separate from azldev's work directory. On an Azure
Linux 4 host, replace `--image-path <qcow2>` with `--provision local`. Local and connect
provisioners allow omitting `--plan` to discover all enabled plans.

### Existing SSH guests: `--provision connect`

Connect runs against an existing guest without creating an image or managing
the guest lifecycle. Use a disposable guest: preparation and tests modify it.
Supply `--guest`, `--user`, and `--key` explicitly; `--port` defaults to 22
and accepts 1–65535. Use a non-root SSH account with passwordless sudo:
azldev passes TMT's `--become` for preparation and execution. The key must be
a regular file; relative key paths resolve against the project directory.
Connect rejects `--image-path`. Only connect accepts `--guest`, `--port`, and
`--key`; virtual also accepts `--user`.

```bash
export TMT_SSH_STRICT_HOST_KEY_CHECKING=yes
export TMT_SSH_USER_KNOWN_HOSTS_FILE=/absolute/path/to/known_hosts
export TMT_SSH_BATCH_MODE=yes
export TMT_SSH_CONNECT_TIMEOUT=30
azldev component test example --provision connect \
  --guest 127.0.0.1 --port 22429 --user tester --key ./test-key \
  --source-dir ./test-tree -O json
```

Populate the known-hosts file with a verified host key before running; for a
non-default port its entry uses `[127.0.0.1]:22429`. azldev inherits the caller's
`TMT_SSH_*` environment unchanged, so TMT can override its default SSH options.
Use these environment settings rather than relying on plan-level SSH options
to override host-key policy. Connect prepends its artifact plugin to the caller's
`TMT_PLUGINS` search path. Before each pull, the plugin uses `sudo setfacl` to
grant the SSH user read and traversal access to the collected files and directories,
including private root-owned test output. These ACLs remain on the guest.

Candidate `--rpm` files are optional **only for connect**. If supplied, TMT copies
and installs them in an inserted prepare step, just as for virtual/local.
Without them, azldev inserts no RPM-install step. The plan's normal preparation
(including `require`/`recommend` dependencies), execution durations, and reporting
remain TMT's responsibility. Connect uses the same JSON results, retained logs,
JUnit reports, and failure handling described below.

### Candidate RPMs: `--rpm` (loose files) vs. build repos

`azldev component test --rpm` installs **exactly** the RPM files you pass, as
mandatory targets (`dnf install ./a.rpm ./b.rpm …`). If two of them conflict —
e.g. `systemd` vs `systemd-standalone-*` — the transaction fails, so you must
hand-filter the glob to drop the ones the tests don't need.

Fedora CI avoids this by **installing from a repo**, not loose files. It has **no
per-package "which RPMs" YAML**: the RPM set is the whole Koji build, delivered to
Testing Farm as an `artifacts` entry. tmt puts those RPMs in an on-the-fly repo
(`createrepo_c`) and runs a resolved `dnf install`/`upgrade`. There the RPMs are a
**candidate pool + a goal**, so the solver honors `Conflicts:`/`Obsoletes:`
metadata and simply omits conflicting extras (like `systemd-standalone-*`) instead
of erroring — no manual exclusion list. (`gating.yaml` is the only per-package
file, and it declares which *test results* are required, not which RPMs to
install.)

The same technique works locally: `createrepo_c` the built RPMs, then
`dnf --repofrompath=cand,/absolute/path/to/repo --setopt=cand.priority=1 upgrade '<pkg>*'`
(dnf accepts a local directory as the `--repofrompath` baseurl) resolves conflicts
for you instead of a hand-rolled `--rpm` filter.

## Structured reports and diagnostic files

Use JSON output to locate retained reports and logs:

```bash
azldev component test example --provision virtual \
  --image-path ./image.qcow2 --rpm ./example.rpm --plan /plans/smoke \
  -O json >artifacts.json
status=$?
```

The output lists attempted catalog entries; execution stops at the first failure.
JSON and CSV keep diagnostics on stderr. Example (paths are illustrative):

```json
[
  {
    "test": "smoke",
    "exitCode": 0,
    "artifactDir": "/home/user/project/build/work/tmt/azldev-test-123",
    "junit": ["001-smoke/native/plans/smoke/report/azldev-junit/junit.xml"]
  }
]
```

`artifactDir` is a fresh directory containing `setup.log`, each invocation's
`runner.log`, and a copied native TMT run directory. Virtual and connect TMT
executions first write into an automatic private host scratch root under
`/var/tmp`; azldev always copies available native artifacts into `artifactDir`,
on both success and failure. Read-only artifact directories are populated before
their original permissions are restored. After a successful copy, azldev removes
the scratch root, even if copied directories were read-only. If the copy itself
fails, the error identifies the original directory so you can recover the
results before `/var/tmp` expires. Pass
`--keep-run-dir` to preserve only that host scratch for debugging; it never
replaces the retained copy, and does not change local-provisioner behavior.
JUnit paths are relative to `artifactDir`; copy the whole directory to retain
diagnostics outside a container. Test-created
payloads may retain restrictive permissions; report discovery does not change them.
Discovery is best-effort: unreadable or invalid artifact paths produce warnings
and are omitted, without changing the command's execution result.
It matches the `report/azldev-junit/junit.xml` path suffix, not report provenance:
test data or copied sources containing the same layout can also appear in `junit`.
Consumers publishing these files should account for that limitation; discovery
does not override TMT's exit status.

TMT's native JUnit reporter is added without replacing existing reporters.
Its default mapping is lossy (`info` becomes skipped; `warn` and `pending`
become errors); native results and detailed logs remain in the artifact directory.
Early failures or interruption can leave no JUnit. Available artifacts are
returned alongside the command error, not reconstructed after execution.

azldev exits **0 on success, 1 on failure**, including TMT's all-skipped and
no-results exits. `exitCode` records the native TMT value, or `null` before
startup/on signal termination. Capture/output failures can fail azldev even if
TMT exited zero. Validation can fail before any artifact row exists.

`--dry-run` previews commands without execution or artifact creation; rows have
an empty directory/report list and null exit code. Cancellation bounds waiting
for inherited output pipes, not guest teardown. SIGKILL cannot guarantee output.
The default retained parent is `<project-work-dir>/tmt`; when no project work
directory is configured, azldev falls back to the current directory. `--work-dir`
sets an explicit host parent instead. Artifacts persist until the caller removes
them. Logs and stderr can contain
sensitive test output or credentials; restrict access before sharing.

## Where plans and tests can live

Because `source` pins the **plan** and `discover` resolves the **tests**, the two
artifacts are decoupled. There are three repository categories a plan or test can
live in:

| Category | Typical URL shape | Contains |
|----------|-------------------|----------|
| **Package / RPM dist-git** | `src.fedoraproject.org/rpms/<name>.git` | Spec + lookaside sources; may also carry `plans/` and/or `tests/`; can expose the packaged tarball to `--dist-git-source` |
| **Dedicated test repo** | `src.fedoraproject.org/tests/<name>.git`, `gitlab.com/redhat/centos-stream/tests/<name>.git` | Standalone `plans/` + `tests/`, versioned independently of the package |
| **Upstream source repo** | e.g. `github.com/containers/skopeo.git` | The project's own code, often with `plans/` + `tests/` alongside it |

How `discover` resolves tests:

- `discover --how fmf` with no `url` → tests come from the **same repo as the
  plan** (co-located).
- `discover --how fmf --url <repo>` → tests come from a **different repo**.
- `discover --how fmf --dist-git-source` → tests are extracted from the
  **packaged source tarball** referenced by the dist-git spec (upstream sources
  fetched via the lookaside cache).

### Scenario matrix

Rows = where the **plan** lives (what `source` points to); columns = where the
**tests** are discovered from. `source` always tracks the plan's repo.

| Plan location ↓ / Tests location → | Same repo as plan | Package dist-git | Dedicated test repo | Upstream source (tarball or repo) |
|---|---|---|---|---|
| **Package / RPM dist-git** | S1 | — | S2 | S3 |
| **Dedicated test repo** | S4 | S5 | — | S6 |
| **Upstream source repo** | S7 | S8 | S9 | — |

### Scenarios in detail

- **S1 — Plan + tests both in the package dist-git.**
  `source` → `rpms/<name>`. The plan's `discover` reads `tests/` from the same
  repo. Example shape: `rpms/util-linux` `/plans/ci`, `rpms/glibc` `/plans/ci`.

- **S2 — Plan in package dist-git, tests in a dedicated test repo.**
  `source` → `rpms/<name>`; the plan's `discover --url` points at
  `tests/<name>`.

- **S3 — Plan in package dist-git, tests from the packaged upstream tarball.**
  `source` → `rpms/<name>`; the plan uses `discover --dist-git-source`, so the
  tests ship inside the upstream source archive. Example shape: `rpms/buildah`
  `/plans`, `rpms/podman` `/plans/system/...`.

- **S4 — Plan + tests both in a dedicated test repo.**
  `source` → `tests/<name>`; everything is co-located there. Most common shape in
  the catalog: `tests/dhcpcd`, `tests/selinux`, `tests/systemd`,
  `tests/hostname`, `tests/rust`, `tests/nodejs`, `tests/php`, `tests/shell`
  (bash), plus centos-stream `tests/chrony` / `tests/net-tools` /
  `tests/memcached`.

- **S5 — Plan in a dedicated test repo, tests in the package dist-git.**
  `source` → `tests/<name>`; the plan's `discover --url` reaches back into
  `rpms/<name>` (or its packaged sources).

- **S6 — Plan in a dedicated test repo, tests from upstream.**
  `source` → `tests/<name>`; the plan discovers tests from the upstream project
  repo or its packaged tarball via a remote `discover --url` /
  `--dist-git-source`.

- **S7 — Plan + tests both in the upstream source repo.**
  `source` → the upstream repo; plan and tests are versioned with the code.
  Example shape: `github.com/containers/skopeo` `/plans`.

- **S8 — Plan in upstream source repo, tests from the package dist-git.**
  `source` → upstream repo; the plan's `discover --url` points at the packaging
  repo. Rare, but expressible.

- **S9 — Plan in upstream source repo, tests in a dedicated test repo.**
  `source` → upstream repo; the plan discovers from a separate `tests/<name>`
  repo. Rare, but expressible.

> **Configuration rule of thumb:** set `source` to whichever repo you would
> `git clone` and then run `tmt plan show <plan>` in. If the plan file is there,
> `source` is correct — regardless of where the tests ultimately resolve from.

## Pinning discipline

- `ref` must be a full 40-character hex commit SHA, never a branch or tag, so
  reruns are reproducible.
- When a plan lives in a component's **RPM dist-git** repo, its `ref` should match
  that component's lock upstream commit, so the plan tracks the packaged version.
- **Independent test repositories** (the `tests/*` and centos-stream repos) do not
  carry Fedora release branches, so they are pinned to their own maintained
  default branch head at the time of authoring.

## Relationship to component rendering

Fedora dist-gits ship their TMT metadata (`.fmf/version`, `plans/*.fmf`,
sometimes `tests/`) right next to the spec. azldev's render step normally filters
rendered output down to files referenced by `Source`/`Patch` tags, which drops
that metadata. If you want to consume a plan straight out of a component's
rendered dist-git instead of pinning a separate `source`, the render file filter
has to be relaxed for that component — see
[`render.skip-file-filter`](../reference/config/components.md#skip-file-filter).
Otherwise, keep the plan pinned via `source` in the catalog as shown above.

## See also

- [Tests — TMT Fields](../reference/config/tests.md#tmt-fields) — reference for
  the `[tests.<name>.tmt]` subtable
- [`azldev component test`](../reference/cli/azldev_component_test.md) — run a
  mapped plan locally
- [TMT documentation](https://tmt.readthedocs.io/) and
  [fmf documentation](https://fmf.readthedocs.io/)
