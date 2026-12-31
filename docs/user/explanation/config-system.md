# Configuration System

The azldev configuration system uses TOML files organized in a hierarchical include structure. This page explains how config files are discovered, loaded, merged, and how configuration inheritance works.

For field-level reference documentation, see the [Reference](../reference/config/config-file.md) pages.

## Config File Discovery

azldev searches for its root config file (`azldev.toml`) by walking up the directory tree from the current working directory. The first `azldev.toml` found becomes the project root, and all relative paths in the configuration are resolved from that file's location.

In addition to the project config, azldev also looks for an optional user-level config file at `${XDG_CONFIG_HOME:-$HOME/.config}/azldev/config.toml`. If present, it is loaded after the project config and may override its settings; any `--config-file` extras still override the user config (see [Load Order](#load-order)). If the file is missing, it is silently ignored.

## Load Order

Configuration is loaded in four phases, in this order:

1. **Embedded defaults** — azldev ships with built-in default values (e.g., tool container tags). These are loaded first and provide baseline configuration.
2. **Project config** — the `azldev.toml` file and all of its transitive includes (project-specific).
3. **User config** — an optional user-level config file at `${XDG_CONFIG_HOME:-$HOME/.config}/azldev/config.toml` (user-specific). If the file does not exist, this phase is skipped silently. When present, the file (and any of its transitive `includes`) is loaded after the project config so that user-level settings override the project config. The location follows the [XDG Base Directory Specification](https://specifications.freedesktop.org/basedir-spec/latest/), so on Linux the default path is `~/.config/azldev/config.toml`.
4. **Extra config files** — any additional config files passed via `--config-file` CLI flags (invocation-specific). These are loaded last and have the highest priority, so an explicit invocation can always override both the project and the user config.

Later phases can override values from earlier phases according to the [merge rules](#merge-rules) described below. The progression project → user → invocation matches the conventional priority order used by most command-line tools.

### Keeping Build Output Out of the Checkout

Because the user config is loaded after the project config, it can redirect the directories that a project configures under its checkout. To keep logs, work files, and build output out of every azldev project's git tree, set absolute paths in `~/.config/azldev/config.toml`:

```toml
[project]
log-dir = "/home/me/azldev/logs"
work-dir = "/home/me/azldev/work"
output-dir = "/home/me/azldev/out"
```

Relative paths in the user config are resolved against the directory containing the user config file, not the project root, so absolute paths are the clearest choice. TOML does not expand `~` or environment variables, so write the full path. Passing `--config-file` with a different `[project]` section still takes precedence over the user config.

## Include Resolution

The `includes` field specifies glob patterns for additional config files to load:

```toml
includes = ["distro/distro.toml", "base/project.toml"]
```

Key behaviors:

- **Relative to the including file.** Paths are resolved relative to the directory containing the file that declares the include — not relative to the project root. For example, if `base/project.toml` declares `includes = ["comps/components.toml"]`, azldev looks for `base/comps/components.toml`.
- **Recursive.** Included files can themselves declare further includes, which are resolved transitively.
- **Depth-first.** The including file is processed first, then each of its includes in depth-first order. This means included files' values are merged on top of the parent's values.
- **Glob patterns** that match no files are silently ignored. However, literal filenames (without wildcard characters `*`, `?`, or `[`) that do not exist produce an error.
- **TOML files only.** All included files must be valid TOML and conform to the [config file schema](../reference/config/config-file.md).

### Example Hierarchy

Here is a typical include hierarchy, showing the actual load order (numbered):

```
1. azldev.toml
   includes = ["distro/distro.toml", "base/project.toml"]
   │
   ├── 2. distro/distro.toml
   │   includes = ["*.distro.toml"]
   │   │
   │   ├── 3. distro/azurelinux.distro.toml
   │   └── 4. distro/fedora.distro.toml
   │
   └── 5. base/project.toml
       includes = ["comps/components.toml", "images/images.toml"]
       │
       ├── 6. base/comps/components.toml
       │   includes = ["**/*.comp.toml", "components-full.toml"]
       │   │
       │   ├── 7.  base/comps/bash/bash.comp.toml
       │   ├── 8.  base/comps/kernel/kernel.comp.toml
       │   ├── ... (other *.comp.toml files)
       │   └── N.  base/comps/components-full.toml
       │
       └── N+1. base/images/images.toml
```

Every file in this tree is a valid azldev config file. The include system stitches them into a single resolved configuration.

## Merge Rules

When multiple files define the same top-level section, azldev applies section-specific merge rules:

| Section | Merge behavior | Duplicates across files |
|---------|---------------|------------------------|
| `components` | Additive with field-level merge | **Allowed** — fields from later files override matching fields in earlier files |
| `component-groups` | Additive (union of all group definitions) | **Error** — each group name must be unique across all files |
| `images` | Additive (union of all image definitions) | **Error** — each image name must be unique across all files |
| `distros` | Additive with field-level merge | **Allowed** — fields from later files override matching fields in earlier files |
| `project` | Field-level override | N/A (single struct, not a map) |
| `tools` | Field-level override | N/A (single struct, not a map) |

### Components

Component definitions are merged additively. If the same component name (e.g., `curl`) appears in multiple files, later files' non-empty fields override earlier ones. This allows splitting a component definition across files — for example, defining the component's general properties in one file and overriding specific details in another.

> **Note:** Slice fields (like `overlays`) are **appended**, not replaced, following the same merge behavior used by component configuration inheritance.

> **Preview:** Components listed in `lockless-components.txt` beside the top-level `azldev.toml` merge with override semantics instead, and their validation runs only after every included file has been merged, so an individual file may hold a partial component definition. Unlisted components retain additive merging and per-file validation. See [Preview the Lock-File-Free Mode](../how-to/preview-without-lockfile.md).

### Component Groups and Images

These are strict-union maps: each name may appear in exactly one config file across the entire include tree. If two files both define `[component-groups.my-group]` or `[images.my-image]`, azldev reports an error. This prevents accidental shadowing and makes it clear where each definition lives.

### Distros

Distro definitions are merged additively. If the same distro name (e.g., `fedora`) appears in multiple files, later files' non-empty fields override earlier ones. This allows splitting a distro definition across files — for example, defining the distro's general properties in one file and version-specific details in another.

> **Note:** Slice fields (like `repos`) are **replaced**, not appended. If a later file defines `repos`, the earlier file's `repos` are discarded entirely.

### Project and Tools

These are simple structs (not maps). Later files' non-empty fields override earlier files' fields. Empty/zero values in later files do not clear values set by earlier files.

## Configuration Inheritance

Component configuration supports a layered inheritance model. When azldev resolves the effective configuration for a component, it assembles it from multiple sources in this order (later layers override earlier ones):

1. **Distro version defaults** — the `default-component-config` defined in the distro version (e.g., `[distros.azurelinux.versions.'4.0'.default-component-config]`)
2. **Project-level defaults** — the `default-component-config` defined at the project root
3. **Component group defaults** — the `default-component-config` from any component groups the component belongs to (applied in alphabetical order by group name)
4. **Component-specific config** — the component's own explicit configuration

This inheritance is applied lazily at resolution time, not at config load time.

### Example

Consider this configuration:

```toml
# In distro config
[distros.azurelinux.versions.'4.0'.default-component-config]
spec = { type = "upstream", upstream-distro = { name = "fedora", version = "43" } }

# In component config — only overrides what's needed
[components.bash]
spec = { type = "upstream", upstream-distro = { name = "fedora", version = "rawhide" } }
```

Here, `bash` inherits the distro-level default spec source (Fedora 43) but overrides it to use `rawhide` instead. All other components that don't specify their own `spec` will use the default Fedora 43 source.

For array fields (like `overlays`), the component's array is **appended** to the inherited array rather than replacing it. This allows distro-level or group-level overlays to apply to all components while individual components add their own.

## Schema Validation

azldev validates each config file against its schema as it is loaded. Unknown fields are rejected by default, catching typos and misconfigurations early. The authoritative schema is available at [`azldev.schema.json`](../../../schemas/azldev.schema.json) and can also be generated with:

```sh
azldev config generate-schema
```

Use `azldev config dump -q -f json` to inspect the fully resolved configuration after all includes are merged, component inheritance is applied, and per-file overlays are expanded. The dump retains the default configuration blocks alongside the resolved component entries, so it is an inspection snapshot and must not be reloaded as project configuration.

JSON output also includes resolved lock data (`locked`) when available and the derived rendered-spec directory (`renderedSpecDir`) when configured. TOML output omits these runtime fields. To exclude them from JSON output, filter it explicitly:

```sh
azldev config dump -q -f json | jq 'del(.components[] | .locked, .renderedSpecDir)'
```

Each image in JSON output also includes `enabledCapabilities`, a derived array of
the TOML capability names explicitly set to `true`. The array follows capability
declaration order and is empty when none are enabled. `enabledCapabilities` is
not accepted as configuration input.

## Related Resources

- [Config File Reference](../reference/config/config-file.md) — root config file structure and field reference
- [JSON Schema](../../../schemas/azldev.schema.json) — machine-readable schema for editor integration
