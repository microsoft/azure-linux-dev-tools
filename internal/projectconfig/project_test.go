// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package projectconfig_test

import (
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_ProjectInfo_MergeUpdatesFrom(t *testing.T) {
	// Create a project info with some initial values.
	projectInfo := &projectconfig.ProjectInfo{
		Description: "A",
		DefaultDistro: projectconfig.DistroReference{
			Name:    "distro",
			Version: "42.0",
		},
	}

	// Create another project info with some updates.
	updates := &projectconfig.ProjectInfo{
		Description: "B",
		DefaultDistro: projectconfig.DistroReference{
			Name:    "otherdistro",
			Version: "1.5",
		},
	}

	// Merge the updates into the original project info.
	err := projectInfo.MergeUpdatesFrom(updates)
	require.NoError(t, err)

	// Verify that the original project info has been updated correctly.
	assert.Equal(t, "B", projectInfo.Description)
	assert.Equal(t, "otherdistro", projectInfo.DefaultDistro.Name)
	assert.Equal(t, "1.5", projectInfo.DefaultDistro.Version)
}

func TestProjectValidateComponentTMT(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		inline projectconfig.ComponentTMTConfig
		refs   []projectconfig.TestRef
		want   error
	}{
		{name: "empty opt-in"},
		{
			name: "invalid kind", inline: projectconfig.ComponentTMTConfig{Kind: "unknown"},
			want: projectconfig.ErrUnknownTestKind,
		},
		{
			name: "missing URL", inline: projectconfig.ComponentTMTConfig{Source: &projectconfig.GitSourceConfig{}},
			want: projectconfig.ErrMissingTestField,
		},
		{
			name: "branch ref", inline: projectconfig.ComponentTMTConfig{
				Source: &projectconfig.GitSourceConfig{GitURL: "https://example.org/repo", Ref: "main"},
			}, want: projectconfig.ErrInvalidGitRef,
		},
		{name: "direct conflict", refs: []projectconfig.TestRef{{Name: "pkg"}}, want: projectconfig.ErrDuplicateTestRef},
		{name: "expanded conflict", refs: []projectconfig.TestRef{{Group: "suite"}}, want: projectconfig.ErrDuplicateTestRef},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := projectconfig.NewProjectConfig()
			cfg.Tests["pkg"] = projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}}
			cfg.TestGroups["suite"] = projectconfig.TestGroup{Tests: []projectconfig.TestRef{{Name: "pkg"}}}
			cfg.Components["pkg"] = projectconfig.ComponentConfig{
				Tests: &projectconfig.ComponentTestsConfig{Tests: testCase.refs, Tmt: &testCase.inline},
			}
			require.ErrorIs(t, cfg.Validate(), testCase.want)
		})
	}
}

func TestProjectValidateSingleTMTMapping(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		refs   []projectconfig.TestRef
		inline *projectconfig.ComponentTMTConfig
		optIn  bool
		want   error
	}{
		{name: "unmapped"},
		{name: "inline", inline: &projectconfig.ComponentTMTConfig{}},
		{name: "dist-git", refs: []projectconfig.TestRef{{Name: "local"}}},
		{name: "external", refs: []projectconfig.TestRef{{Name: "remote"}}},
		{name: "dist-git opt-in", optIn: true},
		{name: "inline dist-git opt-in", optIn: true, inline: &projectconfig.ComponentTMTConfig{}},
		{
			name: "dist-git opt-in and external", optIn: true,
			refs: []projectconfig.TestRef{{Name: "remote"}}, want: projectconfig.ErrInvalidTmtConfig,
		},
		{name: "non-tmt alongside", refs: []projectconfig.TestRef{{Name: "remote"}, {Name: "other"}}},
		{
			name: "mixed", refs: []projectconfig.TestRef{{Name: "local"}, {Name: "remote"}},
			want: projectconfig.ErrInvalidTmtConfig,
		},
		{
			name: "two dist-git", refs: []projectconfig.TestRef{{Name: "local"}, {Name: "local-two"}},
			want: projectconfig.ErrInvalidTmtConfig,
		},
		{
			name: "two external", refs: []projectconfig.TestRef{{Name: "remote"}, {Name: "remote-two"}},
			want: projectconfig.ErrInvalidTmtConfig,
		},
		{
			name: "group", refs: []projectconfig.TestRef{{Group: "suite"}},
			want: projectconfig.ErrInvalidTmtConfig,
		},
		{
			name: "inline and catalog", refs: []projectconfig.TestRef{{Name: "remote"}},
			inline: &projectconfig.ComponentTMTConfig{}, want: projectconfig.ErrInvalidTmtConfig,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := projectconfig.NewProjectConfig()
			if testCase.optIn {
				cfg.Tmt = &projectconfig.TmtDiscoveryConfig{
					DistGit: &projectconfig.TmtDistGitConfig{EnabledComponents: []string{"pkg"}},
				}
			}

			source := map[string]any{"git-url": "https://example.org/tests", "ref": "0123456789012345678901234567890123456789"}
			cfg.Tests = map[string]projectconfig.TestDefinition{
				"local":      {Type: "tmt", Tmt: map[string]any{}},
				"local-two":  {Type: "tmt", Tmt: map[string]any{}},
				"remote":     {Type: "tmt", Tmt: map[string]any{"source": source}},
				"remote-two": {Type: "tmt", Tmt: map[string]any{"source": source}},
				"other": {Type: "pytest", Pytest: map[string]any{
					"working-dir": "tests", "test-paths": []string{"test_smoke.py"},
				}},
			}
			cfg.TestGroups["suite"] = projectconfig.TestGroup{
				Tests: []projectconfig.TestRef{{Name: "local"}, {Name: "remote"}},
			}
			cfg.Components["pkg"] = projectconfig.ComponentConfig{
				Tests: &projectconfig.ComponentTestsConfig{Tests: testCase.refs, Tmt: testCase.inline},
			}

			err := cfg.Validate()
			require.ErrorIs(t, err, testCase.want)

			if testCase.want != nil {
				require.ErrorContains(t, err, "at most one TMT mapping")
			}
		})
	}
}

func TestValidateComponentTestsRejectsInheritedMapping(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"inherited": {Type: "tmt", Tmt: map[string]any{}},
	}
	component := projectconfig.ComponentConfig{
		Name: "pkg",
		Tests: &projectconfig.ComponentTestsConfig{
			Tmt: &projectconfig.ComponentTMTConfig{},
		},
	}
	defaults := projectconfig.ComponentConfig{
		Tests: &projectconfig.ComponentTestsConfig{Tests: []projectconfig.TestRef{{Name: "inherited"}}},
	}

	resolved, err := projectconfig.ResolveComponentConfig(component, defaults, projectconfig.ComponentConfig{}, nil, nil)
	require.NoError(t, err)
	require.ErrorIs(t, cfg.ValidateComponentTests(&resolved), projectconfig.ErrInvalidTmtConfig)
}

func TestProjectValidateTMTDefaults(t *testing.T) {
	defaults := projectconfig.ComponentConfig{Tests: &projectconfig.ComponentTestsConfig{
		Tmt: &projectconfig.ComponentTMTConfig{Source: &projectconfig.GitSourceConfig{
			GitURL: "https://example.org/repo", Ref: "main",
		}},
	}}

	for _, scope := range []string{"", "component-groups.base.", "distros.azl.versions.4."} {
		path := scope + "default-component-config.tests.tmt"
		t.Run(path, func(t *testing.T) {
			cfg := projectconfig.NewProjectConfig()

			switch scope {
			case "":
				cfg.DefaultComponentConfig = defaults
			case "component-groups.base.":
				cfg.ComponentGroups["base"] = projectconfig.ComponentGroupConfig{DefaultComponentConfig: defaults}
			case "distros.azl.versions.4.":
				cfg.Distros["azl"] = projectconfig.DistroDefinition{Versions: map[string]projectconfig.DistroVersionDefinition{
					"4": {DefaultComponentConfig: defaults},
				}}
			}

			err := cfg.Validate()
			require.ErrorIs(t, err, projectconfig.ErrInvalidGitRef)
			require.ErrorContains(t, err, path)
		})
	}
}
