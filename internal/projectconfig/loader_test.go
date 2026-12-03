// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

//nolint:testpackage // Allow to test private functions (i.e., loadAndResolveProjectConfig)
package projectconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//nolint:gochecknoglobals // This is effectively a constant, but we need to compute it.
var testConfigPath = filepath.Join("/project", DefaultConfigFileName)

func TestLoadAndResolveProjectConfig(t *testing.T) {
	ctx := testctx.NewCtx()

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, "/non/existent")
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, config)
}

func TestSharedTMTOptIn(t *testing.T) {
	const (
		declaration = "/project/packages/systemd.comp.toml"
		shared      = "/project/tests/tmt.tests.toml"
	)

	for _, withoutLockfile := range []bool{false, true} {
		for _, order := range [][]string{{declaration, shared}, {shared, declaration}} {
			t.Run(fmt.Sprintf("withoutLockfile=%t/first=%s", withoutLockfile, filepath.Base(order[0])), func(t *testing.T) {
				fs := testctx.NewCtx().FS()
				write := func(path, contents string) {
					t.Helper()
					require.NoError(t, fileutils.MkdirAll(fs, filepath.Dir(path)))
					require.NoError(t, fileutils.WriteFile(fs, path, []byte(contents), fileperms.PrivateFile))
				}
				write(testConfigPath, fmt.Sprintf(`includes = [%q, %q]
[default-component-config]
overlay-files = ["overlays/*.overlay.toml"]`, order[0], order[1]))
				write(declaration, "[components.systemd.tests.tmt]\nkind = 'functional'\nplan = '/declaration'")
				write("/project/packages/overlays/backport.overlay.toml", validBackportOverlayFile)
				write(shared, `[components.systemd.tests]
tests = [{ name = "catalog" }]
[components.systemd.tests.tmt]
plan = "/smoke"
[tests.catalog]
type = "pytest"
kind = "functional"
[tests.catalog.pytest]
working-dir = "catalog"
test-paths = ["tests"]`)

				options := loadOptions{withoutLockfile: withoutLockfile}
				cfg, err := loadAndResolveProjectConfig(fs, options, testConfigPath)
				require.NoError(t, err)
				assert.Contains(t, cfg.Tests, "catalog")
				component := cfg.Components["systemd"]
				require.NotNil(t, component.SourceConfigFile)
				assert.Equal(t, declaration, component.SourceConfigFile.sourcePath)
				require.NotNil(t, component.Tests)
				require.NotNil(t, component.Tests.Tmt)
				assert.Equal(t, []TestRef{{Name: "catalog"}}, component.Tests.Tests)
				assert.Equal(t, TestKindFunctional, component.Tests.Tmt.Kind)

				wantPlan := "/smoke"
				if order[1] == declaration {
					wantPlan = "/declaration"
				}

				assert.Equal(t, wantPlan, component.Tests.Tmt.Plan)
				resolved, err := ResolveComponentConfig(component, cfg.DefaultComponentConfig, ComponentConfig{}, nil, nil)
				require.NoError(t, err)
				expanded, err := ExpandResolvedOverlayFiles(fs, resolved, resolved.SourceConfigFile.Dir(), false)
				require.NoError(t, err)
				assert.Len(t, expanded.Overlays, 2)

				write(shared, "[components.systmed.tests.tmt]")

				cfg, err = loadAndResolveProjectConfig(fs, options, testConfigPath)
				require.ErrorIs(t, err, ErrUndefinedComponent)
				require.ErrorContains(t, err, "systmed")
				require.ErrorContains(t, err, shared)
				assert.Nil(t, cfg)
			})
		}
	}
}

func TestLoadAndResolveProjectConfig_SyntaxError(t *testing.T) {
	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte("///"), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Nil(t, config)
}

func TestLoadAndResolveProjectConfig_BadSchema(t *testing.T) {
	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath,
		[]byte("[non-existent-section]"), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Nil(t, config)
}

func TestLoadAndResolveProjectConfig_BadSchema_PermissiveParsing(t *testing.T) {
	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath,
		[]byte("[non-existent-section]"), fileperms.PrivateFile))

	// With permissive parsing enabled, unknown fields should be silently ignored.
	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)
	assert.NotNil(t, config)
}

func TestLoadAndResolveProjectConfig_PermissiveParsing_PreservesKnownFields(t *testing.T) {
	const configContents = `
[project]
description = "my project"

[some-unknown-section]
key = "value"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	// Strict parsing should fail on the unknown section.
	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Nil(t, config)

	// Permissive parsing should succeed and preserve the known fields.
	config, err = loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)
	require.NotNil(t, config)
	assert.Equal(t, "my project", config.Project.Description)
}

func TestLoadAndResolveProjectConfig_PermissiveParsing_Includes(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["include.toml"]

[project]
description = "my project"
`},
		{"/project/include.toml", `
[project]
log-dir = "artifacts/logs"

[unknown-section]
key = "value"
`},
	}

	ctx := testctx.NewCtx()

	// Write out files.
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	// Strict parsing should fail because the included file has an unknown section.
	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.Error(t, err)
	assert.Nil(t, config)

	// Permissive parsing should succeed and resolve fields from both files.
	config, err = loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testFiles[0].path)
	require.NoError(t, err)
	require.NotNil(t, config)
	assert.Equal(t, "my project", config.Project.Description)
	assert.Equal(t, "/project/artifacts/logs", config.Project.LogDir)
}

func TestLoadAndResolveProjectConfig_TestReferencesResolvedAcrossIncludedFiles(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["components.toml", "tests.toml"]
`},
		{"/project/components.toml", `
[components.bash]
tests.tests = [{ name = "bash-fedora-shell" }]
`},
		{"/project/tests.toml", `
[tests.bash-fedora-shell]
type = "tmt"
kind = "functional"

[tests.bash-fedora-shell.tmt]
plan = "/plans/shell"

[tests.bash-fedora-shell.tmt.source]
git-url = "https://example.com/tmt-tests.git"
ref = "0123456789abcdef0123456789abcdef01234567"
`},
	}

	ctx := testctx.NewCtx()
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)
	require.Contains(t, config.Components, "bash")
	require.Contains(t, config.Tests, "bash-fedora-shell")
	assert.Equal(t, TestKindFunctional, config.Tests["bash-fedora-shell"].Kind)
}

func TestLoadAndResolveProjectConfig_PermissiveParsing_IgnoresValidationError(t *testing.T) {
	// This config is structurally valid TOML but fails semantic validation: the
	// component group references a component that is not defined.
	const configContents = `
[component-groups.my-group]
components = ["missing-component"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	// Strict parsing should fail because the referenced component is undefined.
	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.ErrorIs(t, err, ErrUndefinedComponent)
	assert.Nil(t, config)

	// Permissive parsing should ignore the validation error and return the config.
	config, err = loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)
	require.NotNil(t, config)
	assert.Contains(t, config.ComponentGroups, "my-group")
}

func TestLoadAndResolveProjectConfig_EmptyFile(t *testing.T) {
	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte{}, fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// Check config
	require.NotNil(t, config)
	assert.Empty(t, config.ComponentGroups)
	assert.Empty(t, config.Components)
	assert.Empty(t, config.Distros)
	assert.Empty(t, config.Project.Description)
	assert.Empty(t, config.Project.LogDir)
	assert.Empty(t, config.Project.OutputDir)
	assert.Empty(t, config.Project.WorkDir)
}

func TestLoadAndResolveProjectConfig_ComponentGroup(t *testing.T) {
	const configContents = `
[component-groups.core]
specs = ["SPECS/**/*.spec"]
`

	configDir := filepath.Dir(testConfigPath)

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// Confirm parsed data.
	if assert.Contains(t, config.ComponentGroups, "core") {
		componentGroup := config.ComponentGroups["core"]
		assert.Equal(t, []string{filepath.Join(configDir, "SPECS/**/*.spec")}, componentGroup.SpecPathPatterns)
	}

	require.Len(t, config.ComponentGroups, 1)
}

func TestLoadAndResolveProjectConfig_Component(t *testing.T) {
	const configContents = `
[components.abc]
[components.def]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// Confirm parsed data.
	if assert.Contains(t, config.Components, "abc") {
		comp := config.Components["abc"]
		assert.Equal(t, "abc", comp.Name)
	}

	if assert.Contains(t, config.Components, "def") {
		comp := config.Components["def"]
		assert.Equal(t, "def", comp.Name)
	}

	assert.Len(t, config.Components, 2)
}

func TestLoadAndResolveProjectConfig_Distro(t *testing.T) {
	const configContents = `
[distros.abc]
description = "ABC Distro"
default-version = "9.3"

[distros.abc.versions.'9.3']
description = "ABC 9.3"
release-ver = "9.3"
dist-git-branch = "NinePointThree"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.Distros, "abc") {
		distro := config.Distros["abc"]
		assert.Equal(t, "ABC Distro", distro.Description)
		assert.Equal(t, "9.3", distro.DefaultVersion)

		if assert.Contains(t, distro.Versions, "9.3") {
			version := distro.Versions["9.3"]
			assert.Equal(t, "ABC 9.3", version.Description)
			assert.Equal(t, "9.3", version.ReleaseVer)
			assert.Equal(t, "NinePointThree", version.DistGitBranch)
		}

		assert.Len(t, distro.Versions, 1)
	}

	assert.Len(t, config.Distros, 1)
}

func TestLoadAndResolveProjectConfig_Project(t *testing.T) {
	const configContents = `
[project]
description = "my project"
log-dir = "artifacts/logs"
work-dir = "artifacts/work"
output-dir = "out"
`

	configDir := filepath.Dir(testConfigPath)

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// Validate config, making sure paths were made absolute.
	assert.Equal(t, "my project", config.Project.Description)
	assert.Equal(t, filepath.Join(configDir, "artifacts/logs"), config.Project.LogDir)
	assert.Equal(t, filepath.Join(configDir, "artifacts/work"), config.Project.WorkDir)
	assert.Equal(t, filepath.Join(configDir, "out"), config.Project.OutputDir)
}

func TestLoadAndResolveProjectConfig_Includes(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["include.toml"]

[project]
description = "my project"
`},
		{"/project/include.toml", `
includes = ["subdir/include.toml"]

[project]
description = "overridden"
`},
		{"/project/subdir/include.toml", `
[project]
log-dir = "artifacts/logs"
`},
	}

	ctx := testctx.NewCtx()

	// Write out files.
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	// Validate resolved config.
	assert.Equal(t, "overridden", config.Project.Description)
	assert.Equal(t, "/project/subdir/artifacts/logs", config.Project.LogDir)
}

func TestLoadAndResolveProjectConfig_MergeComponents(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["include.toml"]

[components.abc]
[components.abc.spec]
type = "upstream"
upstream-commit = "aaa1111"
`},
		{"/project/include.toml", `
[components.abc]
[components.abc.spec]
type = "upstream"
upstream-commit = "bbb2222"
`},
	}

	ctx := testctx.NewCtx()

	// Write out files.
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	// The included file is loaded after the parent, so its values override.
	assert.Equal(t, "bbb2222", config.Components["abc"].Spec.UpstreamCommit)
}

func TestLoadAndResolveProjectConfig_DuplicateComponentGroups(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["include.toml"]

[component-groups.abc]
`},
		{"/project/include.toml", `
[component-groups.abc]
`},
	}

	ctx := testctx.NewCtx()

	// Write out files.
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.ErrorIs(t, err, ErrDuplicateComponentGroups)
}

func TestLoadAndResolveProjectConfig_MergeDistros(t *testing.T) {
	// First config defines a distro with one version.
	const configContents1 = `
[distros.abc]
description = "ABC Distro"
default-version = "9.3"

[distros.abc.versions.'9.3']
description = "ABC 9.3"
release-ver = "9.3"
dist-git-branch = "NinePointThree"
`

	// Second config redefines the same distro, overriding the description and adding a new version.
	const configContents2 = `
[distros.abc]
description = "ABC Distro (updated)"

[distros.abc.versions.'10.0']
description = "ABC 10.0"
release-ver = "10.0"
dist-git-branch = "TenPointZero"
`

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	if assert.Contains(t, config.Distros, "abc") {
		distro := config.Distros["abc"]

		// Description should be overridden by the second config.
		assert.Equal(t, "ABC Distro (updated)", distro.Description)

		// Default version should be preserved from the first config.
		assert.Equal(t, "9.3", distro.DefaultVersion)

		// Both versions should be present (merged).
		assert.Len(t, distro.Versions, 2)

		if assert.Contains(t, distro.Versions, "9.3") {
			version := distro.Versions["9.3"]
			assert.Equal(t, "ABC 9.3", version.Description)
			assert.Equal(t, "9.3", version.ReleaseVer)
			assert.Equal(t, "NinePointThree", version.DistGitBranch)
		}

		if assert.Contains(t, distro.Versions, "10.0") {
			version := distro.Versions["10.0"]
			assert.Equal(t, "ABC 10.0", version.Description)
			assert.Equal(t, "10.0", version.ReleaseVer)
			assert.Equal(t, "TenPointZero", version.DistGitBranch)
		}
	}

	assert.Len(t, config.Distros, 1)
}

func TestLoadAndResolveProjectConfig_MergeComponentsAcrossFiles(t *testing.T) {
	// Two separate config files both defining the same component should merge.
	// Later files' non-empty fields override earlier files' fields.
	const configContents1 = `
[components.foo]
[components.foo.spec]
type = "upstream"
upstream-commit = "aaa1111"
`

	const configContents2 = `
[components.foo]
[components.foo.spec]
type = "upstream"
upstream-commit = "bbb2222"
`

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	// The second file's upstream-commit should override the first.
	assert.Equal(t, "bbb2222", config.Components["foo"].Spec.UpstreamCommit)
}

func TestLoadAndResolveProjectConfig_MergeComponentsPreservesEarlierFields(t *testing.T) {
	// When the later file only sets some fields, earlier fields should be preserved.
	const configContents1 = `
[components.curl]
[components.curl.spec]
type = "upstream"
upstream-commit = "abc1234"

[components.curl.build]
with = ["ssl"]

[components.curl.release]
calculation = "auto"
`

	// Second file only overrides upstream-commit; build and release should survive.
	const configContents2 = `
[components.curl]
[components.curl.spec]
type = "upstream"
upstream-commit = "def5678"
`

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	comp := config.Components["curl"]

	// Overridden field should use the later value.
	assert.Equal(t, "def5678", comp.Spec.UpstreamCommit)

	// Fields not set in the later file should be preserved from the earlier file.
	assert.Equal(t, []string{"ssl"}, comp.Build.With)
	assert.Equal(t, ReleaseCalculationAuto, comp.Release.Calculation)
}

func TestLoadAndResolveProjectConfig_MergeComponentsSourceConfigFile(t *testing.T) {
	// SourceConfigFile should point to the last file that contributed to the component.
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["sub/include.toml"]

[components.abc]
[components.abc.spec]
type = "upstream"
upstream-commit = "aaa1111"
`},
		{"/project/sub/include.toml", `
[components.abc]
[components.abc.spec]
type = "upstream"
upstream-commit = "bbb2222"
`},
	}

	ctx := testctx.NewCtx()

	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	comp := config.Components["abc"]
	require.NotNil(t, comp.SourceConfigFile)

	// SourceConfigFile should reference the last file that contributed.
	assert.Equal(t, "/project/sub", comp.SourceConfigFile.dir)
}

func TestLoadAndResolveProjectConfig_MergeComponentsPreservesCustomScriptDirectories(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["sub/include.toml"]

[components.example.spec]
type = "upstream"

[[components.example.source-files]]
filename = "base-generated.tar.gz"
origin.type = "custom"
origin.script = "generate-base.sh"
`},
		{"/project/sub/include.toml", `
[components.example.spec]
type = "upstream"
upstream-commit = "abc1234"

[[components.example.source-files]]
filename = "included-generated.tar.gz"
origin.type = "custom"
origin.script = "generate-included.sh"
`},
	}

	ctx := testctx.NewCtx()

	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	component := config.Components["example"]
	require.Len(t, component.SourceFiles, 2)
	assert.Equal(t, "/project/generate-base.sh", component.SourceFiles[0].Origin.Script)
	assert.Equal(t, "/project/sub/generate-included.sh", component.SourceFiles[1].Origin.Script)
	require.NotNil(t, component.SourceConfigFile)
	assert.Equal(t, "/project/sub", component.SourceConfigFile.dir)
}

func TestLoadAndResolveProjectConfig_MergeLocalComponentUsesSpecDirectoryForCustomScript(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["sub/include.toml"]

[components.example.spec]
type = "local"
path = "specs/example.spec"
`},
		{"/project/sub/include.toml", `
[[components.example.source-files]]
filename = "generated.tar.gz"
origin.type = "custom"
origin.script = "generate.sh"
`},
	}

	ctx := testctx.NewCtx()

	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	component := config.Components["example"]
	require.Len(t, component.SourceFiles, 1)
	assert.Equal(t, "/project/specs/generate.sh", component.SourceFiles[0].Origin.Script)
}

func TestLoadAndResolveProjectConfig_LocalToUpstreamPreservesCustomScriptDeclarationDirectory(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["sub/include.toml"]

[components.example.spec]
type = "local"
path = "specs/example.spec"

[[components.example.source-files]]
filename = "generated.tar.gz"
origin.type = "custom"
origin.script = "generate.sh"
`},
		{"/project/sub/include.toml", `
[components.example.spec]
type = "upstream"
upstream-commit = "0123456789abcdef0123456789abcdef01234567"
`},
	}

	ctx := testctx.NewCtx()

	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	component := config.Components["example"]
	assert.Equal(t, SpecSourceTypeUpstream, component.Spec.SourceType)
	require.Len(t, component.SourceFiles, 1)
	assert.Equal(t, "/project/generate.sh", component.SourceFiles[0].Origin.Script)
}

func TestLoadAndResolveProjectConfig_MergeComponentsMultipleComponents(t *testing.T) {
	// When two files define different components, both should be present.
	// When they also share a component, that component should be merged.
	const configContents1 = `
[components.alpha]
[components.alpha.spec]
type = "upstream"
upstream-commit = "aaa1111"

[components.beta]
[components.beta.spec]
type = "upstream"
upstream-commit = "bbb2222"
`

	const configContents2 = `
[components.alpha]
[components.alpha.spec]
type = "upstream"
upstream-commit = "ccc3333"

[components.gamma]
[components.gamma.spec]
type = "upstream"
`

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	// All three components should be present.
	assert.Len(t, config.Components, 3)
	assert.Contains(t, config.Components, "alpha")
	assert.Contains(t, config.Components, "beta")
	assert.Contains(t, config.Components, "gamma")

	// alpha should have the merged (overridden) commit.
	assert.Equal(t, "ccc3333", config.Components["alpha"].Spec.UpstreamCommit)

	// beta should be unchanged.
	assert.Equal(t, "bbb2222", config.Components["beta"].Spec.UpstreamCommit)
}

func TestLoadAndResolveProjectConfig_MergeComponentsOverlaysAppended(t *testing.T) {
	// Overlays are slice fields — MergeUpdatesFrom with mergo.WithAppendSlice
	// should append later overlays to earlier ones.
	const configContents1 = `
[components.pkg]
[components.pkg.spec]
type = "upstream"

[[components.pkg.overlays]]
type = "spec-add-tag"
tag = "BuildRequires"
value = "openssl-devel"
`

	const configContents2 = `
[components.pkg]

[[components.pkg.overlays]]
type = "spec-add-tag"
tag = "Requires"
value = "libcurl"
`

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	comp := config.Components["pkg"]

	// Both overlays should be present (appended, not replaced).
	require.Len(t, comp.Overlays, 2)
	assert.Equal(t, "BuildRequires", comp.Overlays[0].Tag)
	assert.Equal(t, "Requires", comp.Overlays[1].Tag)
}

func TestLoadAndResolveProjectConfig_ComponentGroupWithMembers(t *testing.T) {
	const configContents = `
[components.foo]
[components.bar]

[component-groups.core]
components = ["foo", "bar"]
description = "Core components"
specs = ["SPECS/**/*.spec"]
`

	configDir := filepath.Dir(testConfigPath)

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// Confirm group parsed correctly.
	if assert.Contains(t, config.ComponentGroups, "core") {
		group := config.ComponentGroups["core"]
		assert.Equal(t, "Core components", group.Description)
		assert.Equal(t, []string{"foo", "bar"}, group.Components)
		assert.Equal(t, []string{filepath.Join(configDir, "SPECS/**/*.spec")}, group.SpecPathPatterns)
	}

	// Confirm GroupsByComponent mapping.
	assert.Contains(t, config.GroupsByComponent, "foo")
	assert.Contains(t, config.GroupsByComponent, "bar")
	assert.Equal(t, []string{"core"}, config.GroupsByComponent["foo"])
	assert.Equal(t, []string{"core"}, config.GroupsByComponent["bar"])
}

func TestLoadAndResolveProjectConfig_ComponentGroupWithMetadata(t *testing.T) {
	const configContents = `
[component-groups.core]
specs = ["SPECS/**/*.spec"]

[component-groups.core.metadata]
category = "upstream-backport"
commits = [{ url = "https://example.com/commit/abc" }]
bugs = [{ url = "https://example.com/bug/1" }]
upstream-status = "upstreamable"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.ComponentGroups, "core") {
		group := config.ComponentGroups["core"]
		require.NotNil(t, group.Metadata)
		assert.Equal(t, OverlayCategoryUpstreamBackport, group.Metadata.Category)
		assert.Equal(t, []URLRef{{URL: "https://example.com/commit/abc"}}, group.Metadata.Commits)
		assert.Equal(t, []URLRef{{URL: "https://example.com/bug/1"}}, group.Metadata.Bugs)
		assert.Equal(t, OverlayUpstreamStatusUpstreamable, group.Metadata.UpstreamStatus)
	}
}

func TestLoadAndResolveProjectConfig_ComponentGroupMetadataMissingCategory(t *testing.T) {
	const configContents = `
[component-groups.core]
specs = ["SPECS/**/*.spec"]

[component-groups.core.metadata]
bugs = [{ url = "https://example.com/bug/1" }]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Nil(t, config)
}

func TestLoadAndResolveProjectConfig_GroupsByComponent_MultipleGroups(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["extra.toml"]

[components.shared]
[components.only-alpha]
[components.only-beta]

[component-groups.alpha]
components = ["shared", "only-alpha"]
`},
		{"/project/extra.toml", `
[component-groups.beta]
components = ["shared", "only-beta"]
`},
	}

	ctx := testctx.NewCtx()
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(testFile.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	// "shared" belongs to both groups.
	assert.ElementsMatch(t, []string{"alpha", "beta"}, config.GroupsByComponent["shared"])

	// "only-alpha" belongs to just alpha.
	assert.Equal(t, []string{"alpha"}, config.GroupsByComponent["only-alpha"])

	// "only-beta" belongs to just beta.
	assert.Equal(t, []string{"beta"}, config.GroupsByComponent["only-beta"])
}

func TestLoadAndResolveProjectConfig_ComponentGroupWithDefaultConfig(t *testing.T) {
	const configContents = `
[components.foo]

[component-groups.core]
components = ["foo"]

[component-groups.core.default-component-config.build]
with = ["tests"]
without = ["docs"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.ComponentGroups, "core") {
		group := config.ComponentGroups["core"]
		assert.Equal(t, []string{"tests"}, group.DefaultComponentConfig.Build.With)
		assert.Equal(t, []string{"docs"}, group.DefaultComponentConfig.Build.Without)
	}

	// Confirm GroupsByComponent mapping.
	assert.Equal(t, []string{"core"}, config.GroupsByComponent["foo"])
}

func TestLoadAndResolveProjectConfig_GroupsByComponent_EmptyMembers(t *testing.T) {
	const configContents = `
[component-groups.empty]
specs = ["SPECS/**/*.spec"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	// No members means no GroupsByComponent entries.
	assert.Empty(t, config.GroupsByComponent)
}

func TestLoadAndResolveProjectConfig_MissingInclude(t *testing.T) {
	const configContents = `
includes = ["include.toml"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, config)
}

func TestLoadAndResolveProjectConfig_IncludePatternMatchesNothing(t *testing.T) {
	const configContents = `
includes = ["*non-existent*.toml"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)
}

func TestLoadAndResolveProjectConfig_DefaultPackageConfig(t *testing.T) {
	const configContents = `
[default-package-config.publish]
rpm-channel = "base"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	assert.Equal(t, "base", config.DefaultPackageConfig.Publish.RPMChannel)
}

func TestLoadAndResolveProjectConfig_DefaultPackageConfig_MergedAcrossFiles(t *testing.T) {
	// First file sets a channel; second file overrides it.
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["extra.toml"]

[default-package-config.publish]
rpm-channel = "base"
`},
		{"/project/extra.toml", `
[default-package-config.publish]
rpm-channel = "stable"
`},
	}

	ctx := testctx.NewCtx()
	for _, f := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(f.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), f.path, []byte(f.contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.NoError(t, err)

	// The later-loaded file wins.
	assert.Equal(t, "stable", config.DefaultPackageConfig.Publish.RPMChannel)
}

func TestLoadAndResolveProjectConfig_DefaultPackageConfig_MergedAcrossTopLevelFiles(t *testing.T) {
	// Two separate top-level config files; the second one overrides the first.
	const (
		configContents1 = `
[default-package-config.publish]
rpm-channel = "first"
`
		configContents2 = `
[default-package-config.publish]
rpm-channel = "second"
`
	)

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.NoError(t, err)

	assert.Equal(t, "second", config.DefaultPackageConfig.Publish.RPMChannel)
}

func TestLoadAndResolveProjectConfig_PackageGroups(t *testing.T) {
	const configContents = `
[package-groups.devel-packages]
description = "Development subpackages"
packages = ["curl-devel", "wget2-devel"]

[package-groups.devel-packages.default-package-config.publish]
rpm-channel = "devel"

[package-groups.debug-packages]
description = "Debug info packages"
packages = ["curl-debuginfo", "curl-debugsource"]

[package-groups.debug-packages.default-package-config.publish]
rpm-channel = "none"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	require.Len(t, config.PackageGroups, 2)

	if assert.Contains(t, config.PackageGroups, "devel-packages") {
		g := config.PackageGroups["devel-packages"]
		assert.Equal(t, "Development subpackages", g.Description)
		assert.Equal(t, []string{"curl-devel", "wget2-devel"}, g.Packages)
		assert.Equal(t, "devel", g.DefaultPackageConfig.Publish.RPMChannel)
	}

	if assert.Contains(t, config.PackageGroups, "debug-packages") {
		g := config.PackageGroups["debug-packages"]
		assert.Equal(t, "Debug info packages", g.Description)
		assert.Equal(t, []string{"curl-debuginfo", "curl-debugsource"}, g.Packages)
		assert.Equal(t, "none", g.DefaultPackageConfig.Publish.RPMChannel)
	}
}

func TestLoadAndResolveProjectConfig_DuplicatePackageGroups(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["extra.toml"]

[package-groups.devel-packages]
packages = ["curl-devel"]
`},
		{"/project/extra.toml", `
[package-groups.devel-packages]
packages = ["wget2-devel"]
`},
	}

	ctx := testctx.NewCtx()
	for _, f := range testFiles {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(f.path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), f.path, []byte(f.contents), fileperms.PrivateFile))
	}

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testFiles[0].path)
	require.ErrorIs(t, err, ErrDuplicatePackageGroups)
}

func TestLoadAndResolveProjectConfig_DuplicatePackageGroupsAcrossTopLevelFiles(t *testing.T) {
	const (
		configContents1 = `
[package-groups.devel-packages]
packages = ["curl-devel"]
`
		configContents2 = `
[package-groups.devel-packages]
packages = ["wget2-devel"]
`
	)

	configPath1 := testConfigPath
	configPath2 := filepath.Join("/project", "extra.toml")

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath1, []byte(configContents1), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), configPath2, []byte(configContents2), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, configPath1, configPath2)
	require.ErrorIs(t, err, ErrDuplicatePackageGroups)
}

func TestLoadAndResolveProjectConfig_PackageGroups_EmptyPackageName(t *testing.T) {
	const configContents = `
[package-groups.bad-group]
packages = ["curl-devel", ""]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "packages[1]")
	assert.Contains(t, err.Error(), "must not be empty")
}

func TestLoadAndResolveProjectConfig_PackageGroups_DuplicatePackageWithinGroup(t *testing.T) {
	const configContents = `
[package-groups.my-group]
packages = ["curl-devel", "wget2-devel", "curl-devel"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "curl-devel")
	assert.Contains(t, err.Error(), "more than once")
}

func TestLoadAndResolveProjectConfig_PackageGroups_DuplicatePackageAcrossGroups(t *testing.T) {
	const configContents = `
[package-groups.group-a]
packages = ["curl-devel", "wget2-devel"]

[package-groups.group-b]
packages = ["wget2-devel", "bash-devel"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "wget2-devel")
	assert.Contains(t, err.Error(), "may only belong to one group")
}

func TestLoadAndResolveProjectConfig_ComponentPackageOverrides(t *testing.T) {
	const configContents = `
[components.curl]

[components.curl.packages.curl-devel.publish]
rpm-channel = "devel"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.Components, "curl") {
		comp := config.Components["curl"]

		if assert.Contains(t, comp.Packages, "curl-devel") {
			assert.Equal(t, "devel", comp.Packages["curl-devel"].Publish.RPMChannel)
		}
	}
}

func TestLoadAndResolveProjectConfig_TestInvalidName(t *testing.T) {
	// Names containing path separators or traversal segments must be rejected at
	// config load time since they are used as path components (e.g., venv directories).
	const configContents = `
[tests."../escape"]
type = "pytest"

[tests."../escape".pytest]
working-dir = "tests"
test-paths = ["test_smoke.py"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid test name")
}

func TestLoadAndResolveProjectConfig_ImageCapabilitiesAndProperties(t *testing.T) {
	const configContents = `
[images.myimage]
description = "Test image"
architectures = ["x86_64"]

[images.myimage.capabilities]
machine-bootable = true
fips-enabled = true
cvm = true

[images.myimage.properties]
openssl-fips-provider = "upstream"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.Images, "myimage") {
		image := config.Images["myimage"]
		caps := image.Capabilities
		assert.True(t, caps.IsFipsEnabled())
		assert.True(t, caps.IsCVM())
		assert.Contains(t, caps.EnabledNames(), "fips-enabled")
		assert.Contains(t, caps.EnabledNames(), "cvm")
		assert.Equal(t, map[string]string{
			"openssl-fips-provider": "upstream",
		}, image.Properties)
	}
}

func TestLoadAndResolveProjectConfig_ImageArchitectures(t *testing.T) {
	const configContents = `
[images.gen1]
architectures = ["x86_64"]
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	gen1Image := config.Images["gen1"]
	assert.Equal(t, []string{"x86_64"}, gen1Image.Architectures)
}

func TestLoadAndResolveProjectConfig_TestDefinitionMetricsEnabled(t *testing.T) {
	const configContents = `
[tests.smoke-test]
type = "lisa"
description = "Smoke test"
metrics-enabled = true

[tests.smoke-test.lisa]
name = "smoke_test"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	if assert.Contains(t, config.Tests, "smoke-test") {
		assert.True(t, config.Tests["smoke-test"].MetricsEnabled)
	}
}

// TestLoadAndResolveProjectConfig_DeprecatedChannelField_DefaultPackageConfig verifies that the
// deprecated 'publish.channel' field is preserved as-is after loading and used as a fallback
// by the channel resolver via [PackagePublishConfig.EffectiveRPMChannel].
func TestLoadAndResolveProjectConfig_DeprecatedChannelField_DefaultPackageConfig(t *testing.T) {
	const configContents = `
[default-package-config.publish]
channel = "rpm-base"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)

	// The deprecated field is preserved; no migration happens at load time.
	assert.Empty(t, config.DefaultPackageConfig.Publish.RPMChannel)
	assert.Equal(t, "rpm-base", config.DefaultPackageConfig.Publish.DeprecatedChannel)
	// The resolver falls back to the deprecated field when rpm-channel is unset.
	assert.Equal(t, "rpm-base", config.DefaultPackageConfig.Publish.EffectiveRPMChannel())
}

// TestLoadAndResolveProjectConfig_DeprecatedChannelField_PackageGroup verifies that the deprecated
// 'publish.channel' field is preserved and used as a fallback by the channel resolver in
// package-group default-package-config.
func TestLoadAndResolveProjectConfig_DeprecatedChannelField_PackageGroup(t *testing.T) {
	const configContents = `
[package-groups.my-group]
packages = ["curl-devel"]

[package-groups.my-group.default-package-config.publish]
channel = "rpm-sdk"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)

	require.Contains(t, config.PackageGroups, "my-group")
	g := config.PackageGroups["my-group"]
	// The deprecated field is preserved; the resolver falls back to it via EffectiveRPMChannel.
	assert.Empty(t, g.DefaultPackageConfig.Publish.RPMChannel)
	assert.Equal(t, "rpm-sdk", g.DefaultPackageConfig.Publish.DeprecatedChannel)
	assert.Equal(t, "rpm-sdk", g.DefaultPackageConfig.Publish.EffectiveRPMChannel())
}

// TestLoadAndResolveProjectConfig_DeprecatedChannelField_ComponentPackage verifies that the deprecated
// 'publish.channel' field is preserved and used as a fallback by the channel resolver in
// per-package component overrides.
func TestLoadAndResolveProjectConfig_DeprecatedChannelField_ComponentPackage(t *testing.T) {
	const configContents = `
[components.curl]

[components.curl.packages.curl-devel.publish]
channel = "devel"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)

	require.Contains(t, config.Components, "curl")
	comp := config.Components["curl"]
	require.Contains(t, comp.Packages, "curl-devel")
	// The deprecated field is preserved; the resolver falls back to it via EffectiveRPMChannel.
	assert.Empty(t, comp.Packages["curl-devel"].Publish.RPMChannel)
	assert.Equal(t, "devel", comp.Packages["curl-devel"].Publish.DeprecatedChannel)
	assert.Equal(t, "devel", comp.Packages["curl-devel"].Publish.EffectiveRPMChannel())
}

// TestLoadAndResolveProjectConfig_DeprecatedChannelField_NotOverriddenByNewField verifies that when
// both 'publish.channel' (deprecated) and 'publish.rpm-channel' are set, rpm-channel takes precedence
// via [PackagePublishConfig.EffectiveRPMChannel].
func TestLoadAndResolveProjectConfig_DeprecatedChannelField_NotOverriddenByNewField(t *testing.T) {
	const configContents = `
[default-package-config.publish]
channel = "old-channel"
rpm-channel = "new-channel"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{permissiveConfigParsing: true}, testConfigPath)
	require.NoError(t, err)

	// Both fields are preserved as loaded.
	assert.Equal(t, "new-channel", config.DefaultPackageConfig.Publish.RPMChannel)
	assert.Equal(t, "old-channel", config.DefaultPackageConfig.Publish.DeprecatedChannel)
	// rpm-channel takes precedence over the deprecated field.
	assert.Equal(t, "new-channel", config.DefaultPackageConfig.Publish.EffectiveRPMChannel(),
		"rpm-channel should take precedence over the deprecated channel field")
}

func TestLoadAndResolveProjectConfig_PytestWorkingDirPreservedAsAuthored(t *testing.T) {
	// Define the pytest test in an included file under a *different* directory
	// than the root config, so the assertions actually exercise per-config-file
	// provenance: a relative 'working-dir' must resolve against the included
	// file's directory, not the root config's directory.
	const rootContents = `
includes = ["sub/included.toml"]
`

	const includedContents = `
[tests.smoke]
type = "pytest"

[tests.smoke.pytest]
working-dir = "tests"
test-paths = ["cases/"]
`

	includedPath := "/project/sub/included.toml"

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(rootContents), fileperms.PrivateFile))
	require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(includedPath)))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), includedPath, []byte(includedContents), fileperms.PrivateFile))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	require.Contains(t, config.Tests, "smoke")
	// working-dir must be preserved exactly as authored, not rewritten to an
	// absolute path at load/dump time.
	assert.Equal(t, "tests", config.Tests["smoke"].Pytest["working-dir"])
	// ...and it resolves against the *included* file's directory at execution
	// time (via recorded provenance), not the root config's directory. This
	// fails if mergeTests stops recording the included file's directory.
	assert.Equal(t, "/project/sub/tests", config.Tests["smoke"].PytestWorkingDir())
}

func TestLoadAndResolveProjectConfig_CircularInclude(t *testing.T) {
	t.Run("direct self-include", func(t *testing.T) {
		ctx := testctx.NewCtx()
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath,
			[]byte(`includes = ["azldev.toml"]`), fileperms.PrivateFile))

		_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
		require.ErrorIs(t, err, ErrCircularInclude)
	})

	t.Run("A includes B, B includes A", func(t *testing.T) {
		ctx := testctx.NewCtx()

		const includePath = "/project/child.toml"

		require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath,
			[]byte(`includes = ["child.toml"]`), fileperms.PrivateFile))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), includePath,
			[]byte(`includes = ["azldev.toml"]`), fileperms.PrivateFile))

		_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
		require.ErrorIs(t, err, ErrCircularInclude)
	})

	t.Run("A includes B includes C includes A", func(t *testing.T) {
		ctx := testctx.NewCtx()

		const (
			bPath = "/project/b.toml"
			cPath = "/project/c.toml"
		)

		require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath,
			[]byte(`includes = ["b.toml"]`), fileperms.PrivateFile))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), bPath,
			[]byte(`includes = ["c.toml"]`), fileperms.PrivateFile))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), cPath,
			[]byte(`includes = ["azldev.toml"]`), fileperms.PrivateFile))

		_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
		require.ErrorIs(t, err, ErrCircularInclude)
	})
}

func TestLoadAndResolveProjectConfig_BuildFailureValidation(t *testing.T) {
	t.Run("failure expected without reason is rejected", func(t *testing.T) {
		const configContents = `
[components.test-pkg]
[components.test-pkg.build.failure]
expected = true
`

		ctx := testctx.NewCtx()
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

		_, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expected-reason")
	})

	t.Run("failure expected with reason is accepted", func(t *testing.T) {
		const configContents = `
[components.test-pkg]
[components.test-pkg.build.failure]
expected = true
expected-reason = "Known upstream issue #456"
`

		ctx := testctx.NewCtx()
		require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))

		config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
		require.NoError(t, err)
		assert.True(t, config.Components["test-pkg"].Build.Failure.Expected)
	})
}

func TestLoadAndResolveProjectConfig_WithoutLockfile_MergesComponents(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["include.toml", "later.toml"]

[components.abc]
spec = { type = "upstream", upstream-distro = { name = "fedora", version = "rawhide" }, upstream-name = "source-abc" }
build = { defines = { with_feature = "1" } }
`},
		{"/project/include.toml", `
[components.abc]
spec = { upstream-commit = "abcdef1234567" }
`},
		{"/project/later.toml", `
[components.abc.release]
calculation = "static"
`},
	}

	ctx := testctx.NewCtx()
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.WriteFile(
			ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile,
		))
	}

	config, err := loadAndResolveProjectConfig(
		ctx.FS(), loadOptions{withoutLockfile: true}, testFiles[0].path,
	)
	require.NoError(t, err)
	require.Contains(t, config.Components, "abc")

	component := config.Components["abc"]
	assert.Equal(t, SpecSourceTypeUpstream, component.Spec.SourceType)
	assert.Equal(t, DistroReference{Name: "fedora", Version: "rawhide"}, component.Spec.UpstreamDistro)
	assert.Equal(t, "source-abc", component.Spec.UpstreamName)
	assert.Equal(t, "abcdef1234567", component.Spec.UpstreamCommit)
	assert.Equal(t, ReleaseCalculationStatic, component.Release.Calculation)
	assert.Equal(t, map[string]string{"with_feature": "1"}, component.Build.Defines)
	require.NotNil(t, component.SourceConfigFile)
	assert.Equal(t, "/project/later.toml", component.SourceConfigFile.sourcePath)
	require.NotNil(t, component.UpstreamCommitConfigFile())
	assert.Equal(t, "/project/include.toml", component.UpstreamCommitConfigFile().sourcePath)
}

func TestLoadAndResolveProjectConfig_CommitOnlyInclude(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["pin.toml", "component.toml"]
`},
		{"/project/pin.toml", `
[components.abc.spec]
upstream-commit = "abcdef1234567"
`},
		{"/project/component.toml", `
[components.abc.spec]
type = "upstream"
upstream-distro = { name = "fedora", version = "rawhide" }
`},
	}

	ctx := testctx.NewCtx()
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.WriteFile(
			ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile,
		))
	}

	testCases := []struct {
		name    string
		options loadOptions
	}{
		{name: "default mode"},
		{name: "lock-file-free mode", options: loadOptions{withoutLockfile: true}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			config, err := loadAndResolveProjectConfig(ctx.FS(), testCase.options, testConfigPath)
			require.NoError(t, err)
			require.Contains(t, config.Components, "abc")
			assert.Equal(t, SpecSourceTypeUpstream, config.Components["abc"].Spec.SourceType)
			assert.Equal(t, "abcdef1234567", config.Components["abc"].Spec.UpstreamCommit)
		})
	}
}

func TestLoadAndResolveProjectConfig_WithoutLockfile_ValidatesCustomScriptBeforeResolvingPath(t *testing.T) {
	t.Run("valid filename is resolved", func(t *testing.T) {
		const configContents = `
[components.abc]
spec = { type = "upstream", upstream-distro = { name = "fedora", version = "rawhide" } }
source-files = [
    { filename = "generated.tar.gz", origin = { type = "custom", script = "generate.sh" } },
]
`

		ctx := testctx.NewCtx()
		require.NoError(t, fileutils.WriteFile(
			ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile,
		))

		config, err := loadAndResolveProjectConfig(
			ctx.FS(), loadOptions{withoutLockfile: true}, testConfigPath,
		)
		require.NoError(t, err)
		require.Len(t, config.Components["abc"].SourceFiles, 1)
		assert.Equal(t, "/project/generate.sh", config.Components["abc"].SourceFiles[0].Origin.Script)
	})

	t.Run("unsafe filename is rejected", func(t *testing.T) {
		const configContents = `
[components.abc.spec]
upstream-commit = "abcdef1234567"

[[components.abc.source-files]]
filename = "generated.tar.gz"
origin = { type = "custom", script = "../generate.sh" }
`

		ctx := testctx.NewCtx()
		require.NoError(t, fileutils.WriteFile(
			ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile,
		))

		_, err := loadAndResolveProjectConfig(
			ctx.FS(), loadOptions{withoutLockfile: true}, testConfigPath,
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid 'script' value")
	})
}

func TestLoadAndResolveProjectConfig_AcceptsCommitWithoutSourceType(t *testing.T) {
	const configContents = `
[components.abc.spec]
upstream-commit = "abcdef1234567"
`

	ctx := testctx.NewCtx()
	require.NoError(t, fileutils.WriteFile(
		ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile,
	))

	testCases := []struct {
		name    string
		options loadOptions
	}{
		{name: "default mode"},
		{name: "lock-file-free mode", options: loadOptions{withoutLockfile: true}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			config, err := loadAndResolveProjectConfig(ctx.FS(), testCase.options, testConfigPath)
			require.NoError(t, err)
			assert.Equal(t, "abcdef1234567", config.Components["abc"].Spec.UpstreamCommit)
		})
	}
}

func TestLoadAndResolveProjectConfig_WithoutLockfile_ComponentOverridesEarlierGeneratedCommit(t *testing.T) {
	testFiles := []struct {
		path     string
		contents string
	}{
		{testConfigPath, `
includes = ["generated.toml", "component.toml"]
`},
		{"/project/generated.toml", `
[components.abc.spec]
upstream-commit = "abcdef1234567"
`},
		{"/project/component.toml", `
[components.abc.spec]
type = "upstream"
upstream-commit = "1234567abcdef"
upstream-distro = { name = "fedora", version = "rawhide" }
`},
	}

	ctx := testctx.NewCtx()
	for _, testFile := range testFiles {
		require.NoError(t, fileutils.WriteFile(
			ctx.FS(), testFile.path, []byte(testFile.contents), fileperms.PrivateFile,
		))
	}

	config, err := loadAndResolveProjectConfig(
		ctx.FS(), loadOptions{withoutLockfile: true}, testConfigPath,
	)
	require.NoError(t, err)
	require.Contains(t, config.Components, "abc")

	component := config.Components["abc"]
	assert.Equal(t, SpecSourceTypeUpstream, component.Spec.SourceType)
	assert.Equal(t, "1234567abcdef", component.Spec.UpstreamCommit)
	require.NotNil(t, component.UpstreamCommitConfigFile())
	assert.Equal(t, "/project/component.toml", component.UpstreamCommitConfigFile().sourcePath)
}

func TestLoadAndResolveProjectConfig_TmtDistGit(t *testing.T) {
	const mainFile = "includes = [\"include.toml\"]\n[components.a]\n[components.b]\n"

	tests := []struct {
		name         string
		main, extra  string
		wantEnabled  []string
		wantErr      error
		wantAnyError bool
	}{
		{
			name:        "merged across files",
			main:        mainFile + "[tmt.dist-git]\nenabled-components = [\"a\"]\n",
			extra:       "[tmt.dist-git]\nenabled-components = [\"b\"]\n",
			wantEnabled: []string{"a", "b"},
		},
		{
			name:    "undefined component",
			main:    mainFile + "[tmt.dist-git]\nenabled-components = [\"missing\"]\n",
			extra:   "",
			wantErr: ErrUndefinedTmtDistGitComponent,
		},
		{
			name:         "duplicate across files",
			main:         mainFile + "[tmt.dist-git]\nenabled-components = [\"a\"]\n",
			extra:        "[tmt.dist-git]\nenabled-components = [\"a\"]\n",
			wantAnyError: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := testctx.NewCtx()
			require.NoError(t, fileutils.MkdirAll(ctx.FS(), "/project"))
			require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(test.main), fileperms.PrivateFile))
			require.NoError(t, fileutils.WriteFile(ctx.FS(), "/project/include.toml", []byte(test.extra), fileperms.PrivateFile))

			config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)

			if test.wantErr != nil {
				require.ErrorIs(t, err, test.wantErr)

				return
			}

			if test.wantAnyError {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, test.wantEnabled, config.Tmt.DistGit.EnabledComponents)
		})
	}
}

func TestLoadAndResolveProjectConfig_TMTOptInForSpecDiscoveredComponent(t *testing.T) {
	ctx := testctx.NewCtx()

	files := map[string]string{
		testConfigPath: `includes = ["tests/tmt.tests.toml"]
[component-groups.core]
specs = ["SPECS/**/*.spec"]
`,
		"/project/tests/tmt.tests.toml": `[components.systemd.tests.tmt]
plan = "/plans/smoke"
`,
		"/project/SPECS/systemd.spec": "Name: systemd\n",
	}
	for path, contents := range files {
		require.NoError(t, fileutils.MkdirAll(ctx.FS(), filepath.Dir(path)))
		require.NoError(t, fileutils.WriteFile(ctx.FS(), path, []byte(contents), fileperms.PrivateFile))
	}

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)

	component, ok := config.Components["systemd"]
	require.True(t, ok)
	require.NotNil(t, component.Tests)
	require.NotNil(t, component.Tests.Tmt)
	assert.Equal(t, "/plans/smoke", component.Tests.Tmt.Plan)
}

func TestLoadAndResolveProjectConfig_TmtDistGitAllowsSpecDiscoveredComponent(t *testing.T) {
	ctx := testctx.NewCtx()
	configContents := `[component-groups.core]
specs = ["SPECS/**/*.spec"]

[tmt.dist-git]
enabled-components = ["systemd"]
`

	require.NoError(t, fileutils.MkdirAll(ctx.FS(), "/project/SPECS"))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), testConfigPath, []byte(configContents), fileperms.PrivateFile))
	require.NoError(t, fileutils.WriteFile(
		ctx.FS(), "/project/SPECS/systemd.spec", []byte("Name: systemd\n"), fileperms.PrivateFile,
	))

	config, err := loadAndResolveProjectConfig(ctx.FS(), loadOptions{}, testConfigPath)
	require.NoError(t, err)
	assert.Equal(t, []string{"systemd"}, config.Tmt.DistGit.EnabledComponents)
}
