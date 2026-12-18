// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package agentskill_test

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/agentskill"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func testParams() agentskill.Params {
	return agentskill.Params{
		Version: "1.2.3-test",
		TopLevelCommands: []agentskill.Command{
			{Name: "component", Short: "Manage components"},
			{Name: "config", Short: "Manage configuration"},
			{Name: "docs", Short: "Generate documentation"},
		},
		Bindings: agentskill.Bindings{
			LockDir:          "locks",
			RenderedSpecsDir: "specs",
			WorkDir:          "build/work",
		},
	}
}

// parseFrontmatter extracts the leading YAML front matter of a Markdown document into a map of
// top-level "key: value" pairs. It is intentionally minimal (no nested structures) since the
// emitted files only use flat scalar fields.
func parseFrontmatter(t *testing.T, doc string) map[string]string {
	t.Helper()

	require.True(t, strings.HasPrefix(doc, "---\n"), "document must start with YAML front matter")

	rest := strings.TrimPrefix(doc, "---\n")
	frontmatter, _, found := strings.Cut(rest, "\n---")
	require.True(t, found, "front matter must be terminated by a '---' line")

	fields := map[string]string{}
	require.NoError(t, yaml.Unmarshal([]byte(frontmatter), &fields))

	return fields
}

// primarySkill returns the built-in azldev skill.
func primarySkill(t *testing.T) agentskill.Skill {
	t.Helper()

	skill, err := agentskill.FindSkill(agentskill.SkillName)
	require.NoError(t, err)

	return skill
}

func TestSkillDocument(t *testing.T) {
	doc, err := agentskill.SkillDocument(agentskill.SkillName, testParams())
	require.NoError(t, err)

	fields := parseFrontmatter(t, doc)

	assert.Equal(t, agentskill.SkillName, fields["name"])
	assert.NotEmpty(t, fields["description"])

	// The full document substitutes the generated command list.
	assert.Contains(t, doc, "- `azldev component`")
	assert.Contains(t, doc, "- `azldev docs`")
}

func TestSkillDocumentUnknown(t *testing.T) {
	_, err := agentskill.SkillDocument("not-a-real-skill", testParams())
	require.Error(t, err)
}

func TestImageSkillDependencyGuidance(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-image", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "Use KIWI 11.0.0 or newer")
		assert.Contains(t, doc, "does not automatically change installed tool versions")
	}
}

func TestOverlayMetadataSkillDocument(t *testing.T) {
	params := testParams()
	params.Bindings = agentskill.Bindings{RenderedSpecsDir: "build/specs"}

	doc, err := agentskill.SkillDocument("azldev-overlay-metadata", params)
	require.NoError(t, err)

	fields := parseFrontmatter(t, doc)
	assert.Equal(t, "azldev-overlay-metadata", fields["name"])

	// A distinctive, validated phrase from the skill body.
	assert.Contains(t, doc, "One `[metadata]` block = one logical change")
	// The verify step substitutes the resolved rendered-specs binding.
	assert.Contains(t, doc, "git diff build/specs/")
}

func TestOverlaysSkillDocumentsPatchApplicationGuidance(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		t.Run(fmt.Sprintf("withoutLockfile=%t", withoutLockfile), func(t *testing.T) {
			doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-overlays", testParams())
			require.NoError(t, err)

			doc = strings.Join(strings.Fields(doc), " ")
			assert.Contains(t, doc, "`rpmspec --parse <rendered-spec>` in the target build environment")
			assert.Contains(t, doc, "Inspect the expanded `%prep` commands and patch references")
			assert.Contains(t, doc, "not an exhaustive list of permitted solutions")
			assert.Contains(t, doc, "report the limitation; do not conclude that application is absent")
			assert.Contains(t, doc, "Successful parsing does not execute preparation")
			assert.Contains(t, doc, "Re-parse after editing and validate source preparation")
			assert.Contains(t, doc, "`patch-add` registers the patch; it does not edit application commands")
			assert.Contains(t, doc, "Verify patch selection, application count, options")
			assert.Contains(t, doc, "Leave existing patch application commands and strip levels unchanged")
			assert.Contains(t, doc, "If you split automatic patch application by adding `-N` to `%autosetup`")
			assert.Contains(t, doc, "original strip level to the newly introduced `%autopatch` command for existing patches")
			assert.Contains(t, doc, "a strip level on `%autosetup -N` is not inherited by a later `%autopatch`")
			assert.Contains(t, doc, "Use the new patch's required strip level")
			assert.Contains(t, doc, "Patch11 requires `-p1`")
			assert.Contains(t, doc, "# Before %autosetup -p2 # After %autosetup -N -p2 %autopatch -p2 -M 10 %autopatch -p1 11")
			assert.Contains(t, doc, "`patch-remove` leaves application commands unchanged")
			assert.Contains(t, doc, "`-m`/`-M` bounds only if needed, not automatically")
		})
	}
}

func TestSkillDocumentUsesBindings(t *testing.T) {
	params := testParams()
	params.Bindings = agentskill.Bindings{
		LockDir:          "build/locks",
		RenderedSpecsDir: "build/specs",
	}

	doc, err := agentskill.SkillDocument("azldev-remove-component", params)
	require.NoError(t, err)

	// The resolved binding values, not azldev's defaults, appear in the rendered body.
	assert.Contains(t, doc, "build/locks/<name>.lock")
	assert.Contains(t, doc, "build/specs/")

	for _, withoutLockfile := range []bool{false, true} {
		removeDoc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-remove-component", params)
		require.NoError(t, err)
		assert.Contains(t, removeDoc, "lockless directories are never")
		assert.Contains(t, removeDoc, "unlisted names follow locked cleanup rules")
	}
}

func TestUpdateComponentSkillStagesRenderedOutputBeforeAmend(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-update-component", testParams())
	require.NoError(t, err)

	assert.Equal(t, 2, strings.Count(doc, "git add specs/<first-char>/<name>/"),
		"both amend workflows must stage the post-commit render")
}

func TestImageSkillDocumentsRuntimeConfigOverride(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-image", testParams())
	require.NoError(t, err)

	assert.Contains(t, doc, "`kiwi-config-override`")
}

func TestImageSkillDocumentsArchitecturesField(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-image", testParams())
	require.NoError(t, err)

	assert.Contains(t, doc, "architectures = ")
	assert.Contains(t, doc, "unrestricted")
}

func TestBuildComponentSkillDocumentsRPMDevBumpspecPreview(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-build-component", testParams())
	require.NoError(t, err)
	assert.Contains(t, doc, "non-standard `Release` tag")
	assert.Contains(t, doc, "temporary `--rpmdev-bumpspec` preview")
	assert.Contains(t, doc, "`rpmdev-packager`, `rpm`, `rpmspec`,\n   `python3`, or the Python RPM module")
	assert.Contains(t, doc, "Without the flag, azldev keeps the legacy static Release calculation.")
	assert.NotContains(t, doc, "rpmdev-bumpspec` or RPM macros")
}

func TestSkillsDocumentUniqueMockRoots(t *testing.T) {
	for _, name := range []string{"azldev-build-component", "azldev-mock"} {
		t.Run(name, func(t *testing.T) {
			doc, err := agentskill.SkillDocument(name, testParams())
			require.NoError(t, err)
			assert.Contains(t, doc, "--unique-mockroot")
			assert.Contains(t, doc, "at most 24 characters")
			assert.Contains(t, doc, "--uniqueext <extension> --shell")
			assert.Contains(t, doc, "--disable-plugin yum_cache")

			withoutLockfileDoc, err := agentskill.NewCatalog(true).SkillDocument(name, testParams())
			require.NoError(t, err)
			assert.Contains(t, withoutLockfileDoc, "--disable-plugin yum_cache")
		})
	}
}

func TestMockSkillDocumentsBootstrapCleanup(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-mock", testParams())
	require.NoError(t, err)
	assert.Contains(t, doc, "Cleanup preserves shared caches.")
	assert.Contains(t, doc, "`mock --help` does not list `bootstrap-cache`")
	assert.Contains(t, doc, "matching unique bootstrap directory")
}

func TestBuildComponentSkillDocumentsTMTArtifactsInBothModes(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-build-component", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "-O json")
		assert.Contains(t, doc, "relative JUnit paths")
		assert.Contains(t, doc, "early failures may have logs but no JUnit")
		assert.Contains(t, doc, "disposable Azure Linux 4 test container")
	}
}

func TestBuildComponentSkillDocumentsTMTProvisioning(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		t.Run(fmt.Sprintf("withoutLockfile=%t", withoutLockfile), func(t *testing.T) {
			doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-build-component", testParams())
			require.NoError(t, err)
			assert.Equal(t, "azldev-build-component", parseFrontmatter(t, doc)["name"])

			doc = strings.Join(strings.Fields(doc), " ")
			for _, guidance := range []string{
				"azldev component test <name>",
				"--rpm <candidate.rpm> --plan /plans/smoke -O json",
				"JSON rows give the test, TMT exit code, artifact directory, and relative JUnit paths.",
				"Keep the command's nonzero exit status; early failures may have logs but no JUnit.",
				"`--work-dir` is host-only",
				"`<project-work-dir>/tmt`, falling back to the current directory",
				"always copy native artifacts back on success or failure",
				"`--keep-run-dir` preserves only that host scratch for debugging",
				"Virtual tests preserve a plan's non-root SSH user, defaulting to `azureuser` when " +
					"the plan omits it or selects root.",
				"Override with `--user <non-root-user>`; the account needs passwordless sudo after provisioning.",
				"Do not enable root SSH.",
				"Virtual and connect runs use automatic short, private `/var/tmp/azldev-tmt-*`",
				"--provision connect --guest <host> --port 22 --user <user> --key <private-key>",
				"Guest, user, and key are required; port defaults to 22.",
				"Relative key paths use the project directory.",
				"Use a non-root user with passwordless sudo; tests modify the guest.",
				"`--rpm` is optional only for connect.",
				"Caller `TMT_PLUGINS` and `TMT_SSH_*` settings are inherited",
				"TMT_SSH_STRICT_HOST_KEY_CHECKING=yes",
				"TMT_SSH_USER_KNOWN_HOSTS_FILE=/absolute/path/to/known_hosts",
				"--source-dir specs/a/azurelinux-repos",
				"azldev comp prepare-sources -p which -o DIR",
				"test `which` with `--source-dir DIR`",
				"Do not use `--provision local` on a development host",
			} {
				assert.Contains(t, doc, guidance)
			}
		})
	}
}

func TestComponentTomlSkillDocumentsRPMDevBumpspecPreview(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-comp-toml", testParams())
	require.NoError(t, err)
	assert.Contains(t, doc, "The temporary `--rpmdev-bumpspec` flag")
	assert.Contains(t, doc, "no bumpspec runtime discovery occurs")
}

func TestComponentSkillDocumentsVendorSource(t *testing.T) {
	for _, mode := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(mode).SkillDocument("azldev-comp-toml", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, `origin.type = "go-vendor"`)
	}
}

func TestOverlaysSkillDocumentsSpecEditorDeprecation(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		t.Run(map[bool]string{false: "lock-file", true: "without-lockfile"}[withoutLockfile], func(t *testing.T) {
			doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-overlays", testParams())
			require.NoError(t, err)
			assert.Contains(t, doc, "The structural editor is the default")
			assert.Contains(t, doc, "The `legacy` editor is deprecated")
			assert.Contains(t, doc, "The former `experimental` value is no longer accepted")
		})
	}
}

func TestComponentTomlSkillDocumentsPerComponentRenderModes(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-comp-toml", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "`lockless-components.txt` beside the top-level `azldev.toml`")
		assert.Contains(t, doc, "all others use lock files")
		assert.Contains(t, doc, "for every command")
		assert.Contains(t, doc, "Local lockless components skip upstream carryover; Release and changelog remain unchanged")
		assert.Contains(t, doc, "TOML defining the local spec path")
		assert.Contains(t, doc, "participate in unchanged-render checks.")
		assert.Contains(t, doc, "detected from project commits")
		assert.Contains(t, doc, "It never prompts and never stages or commits")
		assert.NotContains(t, doc, "--changelog-comment")
	}
}

func TestSkillsDocumentDistGitRepo(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "azldev comp dist-git-repo <name> -o <directory>")
		assert.Contains(t, doc, "--single-branch --no-local")
		assert.Contains(t, doc, "specs/<lowercase-first-letter>/<name>")
		assert.Contains(t, doc, "and git-filter-repo")
	}
}

func TestSkillsDocumentLocklessRPMContext(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "temporary process-local RPM wrapper sets `_sourcedir` and `_specdir`")
		assert.Contains(t, doc, "without changing `HOME` or editing the user's `.rpmmacros`")
		assert.Contains(t, doc, "removed after the invocation")
	}
}

func TestSkillsDocumentLocklessBuildAndQuery(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		catalog := agentskill.NewCatalog(withoutLockfile)
		doc, err := catalog.SkillDocument("azldev", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "`comp query` extracts committed rendered history")
		assert.Contains(t, doc, "Build macros come only from the committed spec, not live TOML settings")
		assert.Contains(t, doc, "Lockless `comp prepare-sources` writes directly to `--output-dir`")
		assert.Contains(t, doc, "including modified and untracked files.")
		assert.Contains(t, doc, "committed component dist-git files; edits in the existing dist-git directory are")
		assert.Contains(t, doc, "removes `.git` after successful preparation, preserving it on failure.")
		assert.Contains(t, doc, "It supports `--skip-overlays`, `--skip-sources`, and `--allow-no-hashes`.")
		assert.Contains(t, doc, "from `--output-dir`")
		assert.Contains(t, doc, "locked queries still read the")
		doc, err = catalog.SkillDocument("azldev-build-component", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "Mock's rpmautospec plugin (Mock 5.3+)")
		assert.Contains(t, doc, "Uncommitted rendered edits are ignored")
		assert.Contains(t, doc, "Locked builds retain their existing")
	}
}

func TestSkillsDocumentLocklessRender(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev", testParams())
		require.NoError(t, err)
		assert.Contains(t, doc, "host `rpmdev-bumpspec`")
		assert.Contains(t, doc, "`--check-only` stops before bumping or replacing output")
		assert.Contains(t, doc, "never uses mock.")
		assert.Contains(t, doc, "Temporary NEVR validation may run host")
		assert.Contains(t, doc, "`rpmautospec process-distgit` against extracted history, without changing rendered output.")
		assert.Contains(t, doc, "all prepared dist-git files except `.git`")
		assert.NotContains(t, doc, "host `spectool` filtering")
		assert.Contains(t, doc, "prepares the changelog before Release")
		assert.Contains(t, doc, "it prepends the current release's entry")
		assert.Contains(t, doc, "runs with uncommitted or untracked files anywhere in the repository")
		assert.Contains(t, doc, "is always read from committed files only")
		assert.Contains(t, doc, "Rendering never stages or commits")
		assert.NotContains(t, doc, "--allow-uncommitted")
		assert.Contains(t, doc, "Version detection and carryover use the post-overlay spec")
		assert.Contains(t, doc, "temporarily amended into the upstream HEAD commit")
		assert.Contains(t, doc, "compares output before the final release bump; `--check-only` stops before that bump")
		assert.Contains(t, doc, "Unchanged lockless renders require `--no-change-rebuild`")
		assert.Contains(t, doc, "Local lockless components skip upstream carryover; Release and changelog remain unchanged")
		assert.Contains(t, doc, "TOML defining the local spec path")
		assert.Contains(t, doc, "They participate in unchanged-render checks.")
		assert.Contains(t, doc, "host `date -Is` output")
		assert.Contains(t, doc, "Upstream non-autorelease rebuilds proceed without a timestamp marker")
		assert.Contains(t, doc, "must manually update their release and changelog")
		assert.Contains(t, doc, "ignores this root marker in both existing output and the working upstream checkout")
		assert.Contains(t, doc, "Lockless failures never write `RENDER_FAILED`")
		assert.Contains(t, doc, "Recovery discards uncommitted changes in that directory and keeps no backups")
		assert.Contains(t, doc, "The new NEVR must be equal or higher for a final autorelease spec")
		assert.Contains(t, doc, "non-autorelease requires a higher NEVR")
		assert.Contains(t, doc, "detected from project commits")
		assert.Contains(t, doc, "Autorelease skips `rpmdev-bumpspec`")
		assert.Contains(t, doc, "Rendering never prompts for a message")
		assert.NotContains(t, doc, "--changelog-comment")
		assert.NotContains(t, doc, "--no-git-commit")
		assert.Contains(t, doc, "`azldev comp make-lockless`")
		assert.Contains(t, doc, "lexical order")
		assert.Contains(t, doc, "without blank lines or duplicates")
		assert.Contains(t, doc, "spaces and tabs after `Release:`")
	}

	doc, err := agentskill.SkillDocument("azldev-refresh-upstream-commit", testParams())
	require.NoError(t, err)
	assert.Contains(t, doc, "Locked renders retain\nworking-tree comparisons")
	assert.Contains(t, doc, "fully parsed committed TOML")
	assert.Contains(t, doc, "No — render uses uncommitted inputs directly")
	assert.Contains(t, doc, "Rendering runs with uncommitted or untracked files anywhere in the repository")
	assert.Contains(t, doc, "It never\nstages or commits anything")
	assert.NotContains(t, doc, "--allow-uncommitted")
	assert.Contains(t, doc, "## RPMAUTOSPEC:")
	assert.Contains(t, doc, "leading integer of the committed,")
	assert.Contains(t, doc, "an omitted `-b` stays omitted")
	assert.Contains(t, doc, "committed file byte-for-byte")
	assert.Contains(t, doc, "Static release carryover runs only when committed output exists and the version")
	assert.Contains(t, doc, "Initial autorelease handling does not depend on version changes")
	assert.Contains(t, doc, "exactly one `Release:` tag in its main package")
	assert.Contains(t, doc, "Lockless autorelease detection uses RPM's expanded source-package `Release`")
	assert.Contains(t, doc, "Detection does not rewrite aliases or change `-b` handling")
	assert.Contains(t, doc, "Locked components retain their existing Release-tag checks")
	assert.Contains(t, doc, "Follow only one level of indirection, not alias chains")
	assert.Contains(t, doc, "preserving the reference and unrelated definitions")
	assert.Contains(t, doc, "Shared main/subpackage aliases are updated only once")
	assert.Contains(t, doc, "Lockless-only rendering ignores `--clean-stale`")
	assert.Contains(t, doc, "never reported as stale or removed by cleanup")
	assert.Contains(t, doc, "use overlays to remove or comment out the extra `Release:` lines")
	assert.Contains(t, doc, "`Release:` values are not carried over or checked for duplicate tags")
	assert.Contains(t, doc, "base only when the version is unchanged")
	assert.Contains(t, doc, "It sets each `%autorelease` tag's base independently to `N + B - 1`")
	assert.Contains(t, doc, "When the version changes, rendering uses the same per-tag `N + B - 1` calculation")
	assert.Contains(t, doc, "The committed changelog is still carried over, not regenerated")
	assert.Contains(t, doc, "A calculated base of `1` omits `-b`")
	assert.Contains(t, doc, "Changelog handling precedes release preparation and is independent of version")
	assert.Contains(t, doc, "retains `%autorelease`, `%autochangelog`")
	assert.Contains(t, doc, "effective upstream distro's `dist-git-branch`")
	assert.Contains(t, doc, "fetches that historical branch before comparing commits")
	assert.Contains(t, doc, "fetches that specific commit hash")
	assert.Contains(t, doc, "update to upstream <component-name> commit <current-hash>")
	assert.Contains(t, doc, "All prepared dist-git files except `.git` are retained")
	assert.Contains(t, doc, "immediately after checking out the pinned upstream commit")
	assert.Contains(t, doc, "that step never repeats the provenance query")
	assert.Contains(t, doc, "prepares the changelog before Release from the")
	assert.Contains(t, doc, "Version detection and carryover use the post-overlay spec")
	assert.Contains(t, doc, "Overlays cannot override the prepared release and changelog")
	assert.Contains(t, doc, "compares output before the final release bump; `--check-only` stops before that bump")
	assert.Contains(t, doc, "Unchanged lockless renders require `--no-change-rebuild`")
	assert.Contains(t, doc, "host `date -Is` output")
	assert.Contains(t, doc, "Upstream non-autorelease rebuilds proceed without a timestamp marker")
	assert.Contains(t, doc, "must manually update their release and changelog")
	assert.Contains(t, doc, "ignores this root marker in both existing output and the working upstream checkout")
	assert.Contains(t, doc, "Lockless failures never write `RENDER_FAILED`")
	assert.Contains(t, doc, "Recovery discards uncommitted changes in that directory and keeps no backups")
	assert.Contains(t, doc, "The new NEVR must be equal or higher for a final autorelease spec")
	assert.Contains(t, doc, "non-autorelease requires a higher NEVR")
	assert.Contains(t, doc, "detected from project commits")
	assert.Contains(t, doc, "Autorelease skips\n`rpmdev-bumpspec`")
	assert.Contains(t, doc, "it prepends the current release's entry")
	assert.Contains(t, doc, "Rendering never prompts for a message")
	assert.NotContains(t, doc, "--changelog-comment")
	assert.NotContains(t, doc, "--no-git-commit")
	assert.Contains(t, doc, "`azldev comp make-lockless`")
	assert.Contains(t, doc, "spaces and tabs after `Release:`")
	assert.NotContains(t, doc, "git commit --amend")
	assert.Contains(t, doc, `azldev comp render -p <name> --commit-message "Describe the component changes"`)
	assert.Contains(t, doc, "Temporary NEVR validation may run host")
	assert.Contains(t, doc, "`rpmautospec process-distgit` against extracted history, without changing rendered output.")
}

func TestSkillsDocumentInheritedOverlayDiscovery(t *testing.T) {
	testCases := []struct {
		skillName string
		expected  []string
	}{
		{
			skillName: "azldev-comp-toml",
			expected: []string{
				"Do not repeat `overlay-files = [\"overlays/*.overlay.toml\"]` in a component that " +
					"already inherits that pattern from `default-component-config`.",
				"Add matching files to its `overlays/` directory instead.",
			},
		},
		{
			skillName: "azldev-overlays",
			expected: []string{
				"If it already inherits `overlay-files = [\"overlays/*.overlay.toml\"]`, add new " +
					"matching files under the component's `overlays/` directory without changing its `.comp.toml`.",
				"An explicit list replaces inherited patterns rather than extending them",
				"`overlay-files = []` disables them.",
			},
		},
		{
			skillName: "azldev-overlay-metadata",
			expected: []string{
				"Reuse the component's existing overlay discovery patterns.",
				"If defaults already cover `overlays/*.overlay.toml`, add the file there without adding a redundant " +
					"`overlay-files` declaration to the component TOML.",
			},
		},
	}

	for _, mode := range []struct {
		name            string
		withoutLockfile bool
	}{
		{name: "default"},
		{name: "without-lockfile", withoutLockfile: true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			catalog := agentskill.NewCatalog(mode.withoutLockfile)

			for _, testCase := range testCases {
				t.Run(testCase.skillName, func(t *testing.T) {
					doc, err := catalog.SkillDocument(testCase.skillName, testParams())
					require.NoError(t, err)

					doc = strings.Join(strings.Fields(doc), " ")
					for _, expected := range testCase.expected {
						assert.Contains(t, doc, expected)
					}
				})
			}
		})
	}
}

func TestOverlaysSkillDocumentsLocklessFinalization(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		doc, err := agentskill.NewCatalog(withoutLockfile).SkillDocument("azldev-overlays", testParams())
		require.NoError(t, err)

		assert.Contains(t, doc, `azldev comp render -p <name> --commit-message "Describe the overlay changes"`)

		if !withoutLockfile {
			assert.Contains(t, doc, "For a locked component, finalize the lock and changelog")
		}

		assert.Contains(t, doc, "For a lockless component, stage and commit the overlay inputs and rendered")
		assert.Contains(t, doc, "Do not update its lock file or re-render after committing")
	}
}

func TestImageSkillDocumentsSKUGroupGuidance(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-image", testParams())
	require.NoError(t, err)

	fields := parseFrontmatter(t, doc)
	assert.Equal(t, "azldev-image", fields["name"])
	assert.Contains(t, doc, "sku-groups = ")
	assert.Contains(t, doc, "[sku-groups.<name>]")
	assert.Contains(t, doc, "multi-SKU performance tests")
	assert.Contains(t, strings.Join(strings.Fields(doc), " "),
		"Combine `--image-path` with `--format` to specify the disk format; "+
			"otherwise it is inferred from the filename extension.")
}

func TestSkillFrontmatterInvariants(t *testing.T) {
	layout := agentskill.DefaultLayout()

	// Every registered skill (current and future) must satisfy the Agent Skills spec.
	for _, skill := range agentskill.Skills() {
		t.Run(skill.Name, func(t *testing.T) {
			doc, err := agentskill.SkillDocument(skill.Name, testParams())
			require.NoError(t, err)
			assert.Contains(t, doc, `description: "`, "skill description must be quoted YAML")

			fields := parseFrontmatter(t, doc)

			assert.Equal(t, path.Base(layout.SkillDir(skill)), fields["name"],
				"skill name must match its parent directory name")
			assert.LessOrEqual(t, len(fields["name"]), 64, "skill name must be at most 64 characters")
			assert.Regexp(t, `^[a-z0-9-]+$`, fields["name"], "skill name must be lowercase, digits, and hyphens")
			assert.NotEmpty(t, fields["description"], "skill description must not be empty")
			assert.LessOrEqual(t, len(fields["description"]), 1024, "skill description must be at most 1024 characters")
		})
	}
}

// fileByPath returns the emitted file with the given repo-relative path.
func fileByPath(t *testing.T, files []agentskill.EmittedFile, relPath string) agentskill.EmittedFile {
	t.Helper()

	for _, file := range files {
		if file.RelPath == relPath {
			return file
		}
	}

	require.Failf(t, "missing emitted file", "no emitted file with path %q", relPath)

	return agentskill.EmittedFile{}
}

func mockSkill(t *testing.T) agentskill.Skill {
	t.Helper()

	skill, err := agentskill.FindSkill("azldev-mock")
	require.NoError(t, err)

	return skill
}

// instructionByName returns the registered instruction with the given name.
func instructionByName(t *testing.T, name string) agentskill.Instruction {
	t.Helper()

	for _, inst := range agentskill.Instructions() {
		if inst.Name == name {
			return inst
		}
	}

	require.Failf(t, "missing instruction", "no instruction named %q", name)

	return agentskill.Instruction{}
}

func TestInstructionsRegistry(t *testing.T) {
	names := make([]string, 0, len(agentskill.Instructions()))
	for _, inst := range agentskill.Instructions() {
		names = append(names, inst.Name)
	}

	assert.Contains(t, names, "azldev")
	assert.Contains(t, names, "comp-toml")
	assert.Contains(t, names, "rendered-specs")

	compToml := instructionByName(t, "comp-toml")
	assert.Equal(t, "**/*.comp.toml,**/components.toml", compToml.ApplyTo)

	skillNames := make([]string, 0, len(compToml.Skills))
	for _, pointer := range compToml.Skills {
		skillNames = append(skillNames, pointer.Skill)
	}

	assert.Contains(t, skillNames, "azldev-comp-toml")
	assert.Contains(t, skillNames, "azldev-overlays")
}

func TestSkillsRegistry(t *testing.T) {
	names := make([]string, 0, len(agentskill.Skills()))
	for _, skill := range agentskill.Skills() {
		names = append(names, skill.Name)
	}

	assert.Contains(t, names, agentskill.SkillName)
	assert.Contains(t, names, "azldev-mock")
	assert.Contains(t, names, "azldev-update-component")
	assert.Contains(t, names, "azldev-remove-component")
	assert.Contains(t, names, "azldev-overlays")
	assert.Contains(t, names, "azldev-comp-toml")
	assert.Contains(t, names, "azldev-add-component")
	assert.Contains(t, names, "azldev-build-component")
	assert.Contains(t, names, "azldev-image")
	assert.Contains(t, names, "azldev-overlay-metadata")
}

func TestRegistryAccessorsReturnCopies(t *testing.T) {
	const mutated = "mutated"

	skills := agentskill.Skills()
	require.NotEmpty(t, skills)
	originalSkillName := skills[0].Name
	skills[0].Name = mutated
	actualSkillName := agentskill.Skills()[0].Name
	skills[0].Name = originalSkillName
	assert.Equal(t, originalSkillName, actualSkillName)

	instructions := agentskill.Instructions()
	require.NotEmpty(t, instructions)
	require.NotEmpty(t, instructions[0].Skills)
	originalInstructionName := instructions[0].Name
	originalPointerSkill := instructions[0].Skills[0].Skill
	instructions[0].Name = mutated
	instructions[0].Skills[0].Skill = mutated
	actualInstructions := agentskill.Instructions()
	actualInstructionName := actualInstructions[0].Name
	actualPointerSkill := actualInstructions[0].Skills[0].Skill
	instructions[0].Name = originalInstructionName
	instructions[0].Skills[0].Skill = originalPointerSkill

	assert.Equal(t, originalInstructionName, actualInstructionName)
	assert.Equal(t, originalPointerSkill, actualPointerSkill)
}

func TestFilesWrapper(t *testing.T) {
	layout := agentskill.DefaultLayout()

	files, err := agentskill.Files(layout, testParams(), false)
	require.NoError(t, err)
	// One provenance file, one wrapper per skill, plus one instruction file per registered instruction.
	require.Len(t, files, len(agentskill.Skills())+len(agentskill.Instructions())+1)

	for _, file := range files {
		if file.RelPath == layout.ProvenanceFile() {
			continue
		}

		assert.Contains(t, file.Content, "Generated by `azldev docs agent`; do not hand-edit.", file.RelPath)
		assert.False(t, strings.HasSuffix(file.Content, "\n\n"), "%s has a trailing blank line", file.RelPath)
	}

	skill := fileByPath(t, files, layout.SkillFile(primarySkill(t))).Content
	assert.Contains(t, skill, "name: "+agentskill.SkillName)
	assert.Contains(t, skill, `description: "`)
	// The wrapper points at the read-only MCP tool and omits the full skill body.
	assert.Contains(t, skill, agentskill.ShowSkillToolName)
	assert.NotContains(t, skill, "Golden rules")

	// The mock wrapper also points at the tool but is not the full body.
	mockWrapper := fileByPath(t, files, layout.SkillFile(mockSkill(t))).Content
	assert.Contains(t, mockWrapper, agentskill.ShowSkillToolName)
	assert.NotContains(t, mockWrapper, "Never install built RPMs")

	// The azldev instruction wrapper applies to azldev.toml and points at the azldev skill by
	// name (never the CLI/MCP tool, which may be unavailable in --full installs).
	azldevInstruction := instructionByName(t, "azldev")
	instructions := fileByPath(t, files, agentskill.InstructionFile(azldevInstruction)).Content
	assert.Contains(t, instructions, `description: "`)
	assert.Contains(t, instructions, `applyTo: "`+agentskill.ConfigGlob+`"`)
	assert.Contains(t, instructions, "`"+agentskill.SkillName+"`")
	assert.NotContains(t, instructions, agentskill.ShowSkillToolName)
	assert.NotContains(t, instructions, "docs agent show")

	// The comp-toml instruction wrapper applies to *.comp.toml and points at its skills by
	// name and purpose.
	compTomlInstruction := instructionByName(t, "comp-toml")
	compTomlWrapper := fileByPath(t, files, agentskill.InstructionFile(compTomlInstruction)).Content
	assert.Contains(t, compTomlWrapper, `applyTo: "**/*.comp.toml,**/components.toml"`)
	assert.Contains(t, compTomlWrapper, "read the `azldev-comp-toml` skill")
	assert.Contains(t, compTomlWrapper, "Read the `azldev-overlays` skill to add or change overlays")
	// The file-format skill is required; mutually exclusive workflow skills are conditional.
	assert.Contains(t, compTomlWrapper, "You MUST read the `azldev-comp-toml` skill")
	assert.NotContains(t, compTomlWrapper, "You MUST read the `azldev-overlays` skill")
	assert.NotContains(t, compTomlWrapper, "docs agent show")

	// The rendered-specs wrapper carries the do-not-edit guardrail and a binding-resolved glob.
	renderedSpecsInstruction := instructionByName(t, "rendered-specs")
	renderedSpecsWrapper := fileByPath(t, files, agentskill.InstructionFile(renderedSpecsInstruction)).Content
	assert.Contains(t, renderedSpecsWrapper, `applyTo: "specs/**/*"`)
	assert.Contains(t, renderedSpecsWrapper, "do not edit them directly")
}

func TestRenderedSpecsInstructionApplyToTracksBindings(t *testing.T) {
	layout := agentskill.DefaultLayout()
	params := testParams()
	params.RenderedSpecsDir = "SPECS"

	files, err := agentskill.Files(layout, params, false)
	require.NoError(t, err)

	inst := instructionByName(t, "rendered-specs")
	wrapper := fileByPath(t, files, agentskill.InstructionFile(inst)).Content

	// The applyTo glob tracks the configured rendered-specs directory.
	assert.Contains(t, wrapper, `applyTo: "SPECS/**/*"`)
}

func TestFilesFull(t *testing.T) {
	layout := agentskill.DefaultLayout()

	files, err := agentskill.Files(layout, testParams(), true)
	require.NoError(t, err)
	require.Len(t, files, len(agentskill.Skills())+len(agentskill.Instructions())+1)

	for _, file := range files {
		if file.RelPath == layout.ProvenanceFile() {
			continue
		}

		assert.Contains(t, file.Content, "Generated by `azldev docs agent`; do not hand-edit.", file.RelPath)
	}

	// In full mode each on-disk SKILL.md inlines the complete skill document.
	assert.Contains(t, fileByPath(t, files, layout.SkillFile(primarySkill(t))).Content, "overlay system")
	assert.Contains(t, fileByPath(t, files, layout.SkillFile(mockSkill(t))).Content, "azldev adv mock shell")
}

func TestFilesVersionOnlyChangesProvenance(t *testing.T) {
	layout := agentskill.DefaultLayout()
	provenancePath := layout.ProvenanceFile()

	for _, full := range []bool{false, true} {
		t.Run(map[bool]string{false: "wrapper", true: "full"}[full], func(t *testing.T) {
			oldParams := testParams()
			oldParams.Version = "1.2.3"
			oldFiles, err := agentskill.Files(layout, oldParams, full)
			require.NoError(t, err)

			newParams := testParams()
			newParams.Version = "1.2.4"
			newFiles, err := agentskill.Files(layout, newParams, full)
			require.NoError(t, err)
			require.Len(t, newFiles, len(oldFiles))

			changedPaths := []string{}

			for _, oldFile := range oldFiles {
				newFile := fileByPath(t, newFiles, oldFile.RelPath)
				if oldFile.Content != newFile.Content {
					changedPaths = append(changedPaths, oldFile.RelPath)
				}
			}

			assert.Equal(t, []string{provenancePath}, changedPaths)

			var generated struct {
				Generator     string `json:"generator"`
				AzldevVersion string `json:"azldevVersion"`
				Full          bool   `json:"full"`
			}
			require.NoError(t, json.Unmarshal([]byte(fileByPath(t, newFiles, provenancePath).Content), &generated))
			assert.Equal(t, "azldev docs agent install", generated.Generator)
			assert.Equal(t, "1.2.4", generated.AzldevVersion)
			assert.Equal(t, full, generated.Full)
		})
	}
}

func TestFilesGitHubLayout(t *testing.T) {
	layout := agentskill.Layout{
		SkillsDir: ".github/skills",
	}

	files, err := agentskill.Files(layout, testParams(), false)
	require.NoError(t, err)
	require.Len(t, files, len(agentskill.Skills())+len(agentskill.Instructions())+1)
	fileByPath(t, files, layout.ProvenanceFile())

	// The github layout places skills under .github/skills with their plain (namespaced) names.
	azldevSkill := fileByPath(t, files, ".github/skills/azldev/SKILL.md")
	assert.Contains(t, azldevSkill.Content, "name: azldev")

	mockFile := fileByPath(t, files, ".github/skills/azldev-mock/SKILL.md")
	assert.Contains(t, mockFile.Content, "name: azldev-mock")
}

// schemaEnum extracts values from an authoritative jsonschema enum tag.
func schemaEnum(t *testing.T, structType reflect.Type, fieldName string) []string {
	t.Helper()

	field, ok := structType.FieldByName(fieldName)
	require.Truef(t, ok, "%s must have a %s field", structType.Name(), fieldName)

	var values []string

	for _, part := range strings.Split(field.Tag.Get("jsonschema"), ",") {
		if value, found := strings.CutPrefix(part, "enum="); found {
			values = append(values, value)
		}
	}

	require.NotEmptyf(t, values, "expected enum values in %s.%s jsonschema tag", structType.Name(), fieldName)

	return values
}

// TestOverlaysSkillCoversSchemaEnums is a drift guard: the azldev-overlays skill must
// document every overlay type, metadata category, and upstream status defined in code.
func TestOverlaysSkillCoversSchemaEnums(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-overlays", agentskill.Params{})
	require.NoError(t, err)

	schemaFields := []struct {
		structType reflect.Type
		fieldName  string
	}{
		{reflect.TypeOf(projectconfig.ComponentOverlay{}), "Type"},
		{reflect.TypeOf(projectconfig.OverlayMetadata{}), "Category"},
		{reflect.TypeOf(projectconfig.OverlayMetadata{}), "UpstreamStatus"},
	}

	for _, schemaField := range schemaFields {
		for _, value := range schemaEnum(t, schemaField.structType, schemaField.fieldName) {
			assert.Containsf(t, doc, "`"+value+"`",
				"azldev-overlays skill must document %s.%s value %q",
				schemaField.structType.Name(), schemaField.fieldName, value)
		}
	}
}

// TestOverlayMetadataSkillCoversSchemaEnums is a drift guard: the azldev-overlay-metadata
// skill must document every metadata category and upstream status defined in code.
func TestOverlayMetadataSkillCoversSchemaEnums(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-overlay-metadata", agentskill.Params{})
	require.NoError(t, err)

	schemaFields := []struct {
		structType reflect.Type
		fieldName  string
	}{
		{reflect.TypeOf(projectconfig.OverlayMetadata{}), "Category"},
		{reflect.TypeOf(projectconfig.OverlayMetadata{}), "UpstreamStatus"},
	}

	for _, schemaField := range schemaFields {
		for _, value := range schemaEnum(t, schemaField.structType, schemaField.fieldName) {
			assert.Containsf(t, doc, "`"+value+"`",
				"azldev-overlay-metadata skill must document %s.%s value %q",
				schemaField.structType.Name(), schemaField.fieldName, value)
		}
	}
}

// TestImageSkillCoversCapabilities is a drift guard: the azldev-image skill must
// document every boolean capability and the extensible properties bag.
func TestImageSkillCoversCapabilities(t *testing.T) {
	doc, err := agentskill.SkillDocument("azldev-image", agentskill.Params{})
	require.NoError(t, err)

	capabilitiesType := reflect.TypeOf(projectconfig.ImageCapabilities{})
	boolPointerType := reflect.TypeOf((*bool)(nil))

	for i := range capabilitiesType.NumField() {
		field := capabilitiesType.Field(i)
		if field.Type != boolPointerType {
			continue
		}

		tomlName, _, _ := strings.Cut(field.Tag.Get("toml"), ",")
		require.NotEmptyf(t, tomlName, "expected TOML name for ImageCapabilities.%s", field.Name)
		assert.Containsf(t, doc, "`"+tomlName+"`",
			"azldev-image skill must document boolean capability %q", tomlName)
	}

	assert.Contains(t, doc, "`properties`")
	assert.Contains(t, doc, "openssl-fips-provider")
}

// TestCatalog_SkillsByMode verifies that each mode advertises the skill describing
// how it maintains resolved component state, including both workflows by default.
func TestCatalog_SkillsByMode(t *testing.T) {
	defaultNames := skillNamesOf(agentskill.NewCatalog(false))
	assert.Contains(t, defaultNames, "azldev-update-component")
	assert.Contains(t, defaultNames, "azldev-refresh-upstream-commit")

	withoutLockfileNames := skillNamesOf(agentskill.NewCatalog(true))
	assert.Contains(t, withoutLockfileNames, "azldev-refresh-upstream-commit")
	assert.NotContains(t, withoutLockfileNames, "azldev-update-component")

	// The two catalogs otherwise describe the same set of skills, in the same order.
	assert.Len(t, withoutLockfileNames, len(defaultNames)-1)
}

// TestCatalog_SkillContentByMode verifies that the rendered skill bodies describe
// the mode's own workflow.
func TestCatalog_SkillContentByMode(t *testing.T) {
	params := testParams()
	params.UpstreamCommitsDir = "base/upstream-commits"

	defaultDoc, err := agentskill.NewCatalog(false).SkillDocument("azldev-add-component", params)
	require.NoError(t, err)
	assert.Contains(t, defaultDoc, "azldev comp update")
	assert.Contains(t, defaultDoc, "locks/<name>.lock")

	withoutLockfileDoc, err := agentskill.NewCatalog(true).SkillDocument("azldev-add-component", params)
	require.NoError(t, err)
	assert.Contains(t, withoutLockfileDoc, "azldev comp refresh-upstream-commit")
	assert.Contains(t, withoutLockfileDoc, "base/upstream-commits/<name>.toml")
	assert.NotContains(t, withoutLockfileDoc, "azldev comp update")
}

// TestCatalog_InstructionsPointAtModeSkills verifies that instruction wrappers point
// at the skill that exists in the active mode.
func TestCatalog_InstructionsPointAtModeSkills(t *testing.T) {
	for _, withoutLockfile := range []bool{false, true} {
		catalog := agentskill.NewCatalog(withoutLockfile)
		names := skillNamesOf(catalog)

		for _, inst := range catalog.Instructions() {
			for _, pointer := range inst.Skills {
				assert.Contains(t, names, pointer.Skill,
					"instruction %q points at a skill that is not registered in this mode", inst.Name)
			}
		}
	}
}

// skillNamesOf returns the names of the catalog's skills.
func skillNamesOf(catalog agentskill.Catalog) []string {
	skills := catalog.Skills()
	names := make([]string, 0, len(skills))

	for _, skill := range skills {
		names = append(names, skill.Name)
	}

	return names
}
