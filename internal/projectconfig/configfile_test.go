// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package projectconfig_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestProjectConfigFileValidation_EmptyFile(t *testing.T) {
	file := projectconfig.ConfigFile{}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_TmtDistGit(t *testing.T) {
	var file projectconfig.ConfigFile

	decoder := toml.NewDecoder(bytes.NewBufferString(`[tmt.dist-git]
enabled-components = ["bash", "hostname", "selinux-policy", "util-linux"]
`)).DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&file))
	require.NoError(t, file.Validate())
	require.NotNil(t, file.Tmt)
	require.NotNil(t, file.Tmt.DistGit)
	assert.Equal(t, []string{"bash", "hostname", "selinux-policy", "util-linux"}, file.Tmt.DistGit.EnabledComponents)

	for _, names := range [][]string{{"bash", "bash"}, {""}} {
		file.Tmt.DistGit.EnabledComponents = names
		require.Error(t, file.Validate())
	}

	file.Tmt.DistGit.EnabledComponents = nil
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_TestDefinitionMismatchedSubtable(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type:   "pytest",
				Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
				Lisa:   map[string]any{"suite": "vm"},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrMismatchedTestSubtable)
	assert.Contains(t, err.Error(), "invalid test")
	assert.Contains(t, err.Error(), "smoke")
	assert.Contains(t, err.Error(), "lisa")
}

func TestProjectConfigFileValidation_TestDefinitionMatchingSubtable(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type:   "pytest",
				Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
			},
		},
	}

	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_TmtTestDefinitionPlanAndSourceOptional(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"hostname": {
				Type: "tmt",
				// Neither 'plan' nor 'source' set: valid when the caller supplies
				// the test source directly (e.g. 'azldev component test --source-dir').
				Tmt: map[string]any{},
			},
		},
	}

	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_TmtTestDefinitionValidPlanAndSource(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"bash-fedora-shell": {
				Type: "tmt",
				Tmt: map[string]any{
					"plan": "/plans/shell",
					"source": map[string]any{
						"git-url": "https://example.com/tmt-tests.git",
						"ref":     "0123456789abcdef0123456789abcdef01234567",
					},
				},
			},
		},
	}

	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_TmtTestDefinitionEmptyPlanRejected(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"hostname": {
				Type: "tmt",
				Tmt:  map[string]any{"plan": ""},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidTmtConfig)
	assert.Contains(t, err.Error(), "tmt.plan")
}

func TestProjectConfigFileValidation_TmtTestDefinitionNonTableSourceRejected(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"hostname": {
				Type: "tmt",
				Tmt:  map[string]any{"source": "https://example.com/tmt-tests.git"},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidTmtConfig)
	assert.Contains(t, err.Error(), "tmt.source")
	assert.Contains(t, err.Error(), "table")
}

func TestProjectConfigFileValidation_TestDefinitionRequiredSubtablePresentButEmpty(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type:   "pytest",
				Pytest: map[string]any{},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidPytestConfig)
	assert.Contains(t, err.Error(), "working-dir")
}

func TestProjectConfigFileValidation_TestDefinitionDisallowedSubtablePresentButEmpty(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type:   "pytest",
				Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
				Lisa:   map[string]any{},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrMismatchedTestSubtable)
	assert.Contains(t, err.Error(), "smoke")
	assert.Contains(t, err.Error(), "lisa")
}

func TestProjectConfigFileValidation_ADOPipelineTestDefinition(t *testing.T) {
	var file projectconfig.ConfigFile

	decoder := toml.NewDecoder(bytes.NewBufferString(`[tests.image-smoke]
type = "ado-pipeline"
kind = "functional"
required-capabilities = ["machine-bootable"]

[tests.image-smoke.ado-pipeline]
ref = "refs/heads/release/4.0"
commit = "0123456789abcdef0123456789abcdef01234567"
`)).DisallowUnknownFields()
	require.NoError(t, decoder.Decode(&file))
	require.NoError(t, file.Validate())
	assert.Equal(t, map[string]any{
		"ref":    "refs/heads/release/4.0",
		"commit": "0123456789abcdef0123456789abcdef01234567",
	}, file.Tests["image-smoke"].ADOPipeline)

	file.Tests["image-smoke"] = projectconfig.TestDefinition{Type: projectconfig.TestTypeADOPipeline}
	assert.NoError(t, file.Validate(), "the ado-pipeline subtable is optional")
}

func TestProjectConfigFileValidation_ADOPipelineTestDefinitionInvalidSubtable(t *testing.T) {
	testCases := map[string]map[string]any{
		"ref without refs/ prefix": {"ref": "main"},
		"pull request ref":         {"ref": "refs/pull/1/merge"},
		"ref with empty name":      {"ref": "refs/heads/"},
		"ref with trailing slash":  {"ref": "refs/heads/main/"},
		"ref with whitespace":      {"ref": "refs/heads/my branch"},
		"non-string ref":           {"ref": 1},
		"short commit":             {"commit": "0123456"},
		"non-hex commit":           {"commit": "zz23456789abcdef0123456789abcdef01234567"},
		"non-string commit":        {"commit": true},
	}

	for name, adoPipeline := range testCases {
		t.Run(name, func(t *testing.T) {
			file := projectconfig.ConfigFile{
				Tests: map[string]projectconfig.TestDefinition{"image-smoke": {
					Type:        projectconfig.TestTypeADOPipeline,
					ADOPipeline: adoPipeline,
				}},
			}

			err := file.Validate()
			require.Error(t, err)
			require.ErrorIs(t, err, projectconfig.ErrInvalidADOPipelineConfig)
			assert.Contains(t, err.Error(), "image-smoke")
		})
	}
}

func TestProjectConfigFileValidation_ADOPipelineSubtableRejectedOnOtherTypes(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{"smoke": {
			Type:        "lisa",
			Lisa:        map[string]any{"testcase-name": "smoke_test"},
			ADOPipeline: map[string]any{"ref": "refs/heads/main"},
		}},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrMismatchedTestSubtable)
	assert.Contains(t, err.Error(), "ado-pipeline")
}

func TestProjectConfigFileValidation_ADOPipelineTestDefinitionRejectsFrameworkSubtables(t *testing.T) {
	testCases := map[string]projectconfig.TestDefinition{
		"pytest": {Type: projectconfig.TestTypeADOPipeline, Pytest: map[string]any{}},
		"lisa":   {Type: projectconfig.TestTypeADOPipeline, Lisa: map[string]any{}},
		"tmt":    {Type: projectconfig.TestTypeADOPipeline, Tmt: map[string]any{}},
	}

	for subtable, definition := range testCases {
		t.Run(subtable, func(t *testing.T) {
			file := projectconfig.ConfigFile{
				Tests: map[string]projectconfig.TestDefinition{"image-smoke": definition},
			}

			err := file.Validate()
			require.Error(t, err)
			require.ErrorIs(t, err, projectconfig.ErrMismatchedTestSubtable)
			assert.Contains(t, err.Error(), subtable)
		})
	}
}

func TestProjectConfigFileValidation_TestDefinitionInvalidKind(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type:   "pytest",
				Kind:   projectconfig.TestKind("unknown-kind"),
				Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrUnknownTestKind)
	assert.Contains(t, err.Error(), "unknown-kind")
}

func TestProjectConfigFileValidation_LisaSelectionMissing(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type: "lisa",
				Lisa: map[string]any{
					"source": map[string]any{"git-url": "https://example.com/lisa.git", "ref": "main"},
				},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidLisaSelection)
	assert.Contains(t, err.Error(), "must set at least one LISA selector")
}

func TestProjectConfigFileValidation_LisaSelectionCriteriaValid(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type: "lisa",
				Lisa: map[string]any{
					"criteria": map[string]any{"priority": []any{1, 2}, "tags": []any{"vm", "smoke"}},
				},
			},
			"perf": {
				Type: "lisa",
				Lisa: map[string]any{
					"criteria": []any{
						map[string]any{"area": "network", "category": "performance"},
						map[string]any{"testcase-names": []any{"case_a", "case_b"}},
					},
				},
			},
		},
	}

	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_LisaSelectionUnsupportedCriteriaKey(t *testing.T) {
	file := projectconfig.ConfigFile{
		Tests: map[string]projectconfig.TestDefinition{
			"smoke": {
				Type: "lisa",
				Lisa: map[string]any{
					"criteria": map[string]any{"suite": "smoke"},
				},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidLisaSelection)
	assert.Contains(t, err.Error(), "unsupported selector")
}

func TestProjectConfigValidation_UndefinedTestReferenceInGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {
			Tests: []projectconfig.TestRef{{Name: "does-not-exist"}},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrUndefinedTest)
	assert.Contains(t, err.Error(), "does-not-exist")
}

func TestProjectConfigValidation_UndefinedTestGroupReferenceInComponent(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Components = map[string]projectconfig.ComponentConfig{
		"openssl": {
			Tests: &projectconfig.ComponentTestsConfig{
				Tests: []projectconfig.TestRef{{Group: "missing-group"}},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrUndefinedTestGroup)
	assert.Contains(t, err.Error(), "missing-group")
}

func TestProjectConfigValidation_InvalidTestReferenceShapeInImage(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Architectures: []string{"x86_64"},
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{{Name: "smoke", Group: "bvt"}},
			},
		},
	}
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {Tests: []projectconfig.TestRef{{Name: "smoke"}}},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrInvalidTestRef)
	assert.Contains(t, err.Error(), "exactly one")
}

func TestProjectConfigValidation_DuplicateTestReferenceInGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {
			Tests: []projectconfig.TestRef{
				{Name: "smoke"},
				{Name: "smoke"},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
	assert.Contains(t, err.Error(), "duplicates")
	assert.Contains(t, err.Error(), "smoke")
}

func TestProjectConfigValidation_DuplicateTestGroupReferenceInImage(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {
			Tests: []projectconfig.TestRef{{Name: "smoke"}},
		},
	}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Architectures: []string{"x86_64"},
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{
					{Group: "bvt"},
					{Group: "bvt"},
				},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
	assert.Contains(t, err.Error(), "duplicates")
	assert.Contains(t, err.Error(), "bvt")
}

func TestProjectConfigValidation_SameGroupDifferentSKUGroupsAllowed(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {Tests: []projectconfig.TestRef{{Name: "smoke"}}},
	}
	cfg.SKUGroups["amd"] = projectconfig.SKUGroup{Arch: projectconfig.SKUArchAMD64, VMSizes: []string{"Standard_D4s_v5"}}
	cfg.SKUGroups["arm"] = projectconfig.SKUGroup{Arch: projectconfig.SKUArchARM64, VMSizes: []string{"Standard_D4ps_v5"}}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{
					{Group: "bvt", SKUGroups: []string{"amd", "arm"}},
				},
			},
		},
	}

	// Same group fanned over two different SKU groups is allowed.
	require.NoError(t, cfg.Validate())
}

func TestProjectConfigValidation_SameGroupSameSKUGroupDuplicate(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {Tests: []projectconfig.TestRef{{Name: "smoke"}}},
	}
	cfg.SKUGroups["amd"] = projectconfig.SKUGroup{Arch: projectconfig.SKUArchAMD64, VMSizes: []string{"Standard_D4s_v5"}}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{
					{Group: "bvt", SKUGroups: []string{"amd", "amd"}},
				},
			},
		},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
	assert.Contains(t, err.Error(), "sku-group")
}

func TestProjectConfigValidation_EmptySKUGroupsListRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Tests: &projectconfig.ImageTestsConfig{
				// Explicit empty list (sku-groups = []) must be rejected.
				Tests: []projectconfig.TestRef{{Name: "smoke", SKUGroups: []string{}}},
			},
		},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidTestRef)
	assert.Contains(t, err.Error(), "empty 'sku-groups'")
}

func TestProjectConfigValidation_DuplicateSKUGroupsOnEmptyGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	// Empty group has no members to expand, so duplicate sku-groups must still be
	// rejected by the pre-expansion uniqueness check.
	cfg.TestGroups = map[string]projectconfig.TestGroup{"empty": {}}
	cfg.SKUGroups["perf"] = projectconfig.SKUGroup{Arch: projectconfig.SKUArchAMD64, VMSizes: []string{"Standard_D4s_v5"}}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"base": {
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{
					{Group: "empty", SKUGroups: []string{"perf", "perf"}},
				},
			},
		},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
	assert.Contains(t, err.Error(), "sku-group")
}

func TestProjectConfigValidation_ImageSKUGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{"Standard_D4s_v5", "Standard_L8s_v3"},
	}
	cfg.VMSKUs["Standard_D4s_v5"] = map[string]any{"vcpus": 4}
	cfg.VMSKUs["Standard_L8s_v3"] = map[string]any{"vcpus": 8}
	cfg.Images["vm-base"] = projectconfig.ImageConfig{
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{{Group: "multi-sku", SKUGroups: []string{"performance"}}},
		},
	}
	cfg.TestGroups["multi-sku"] = projectconfig.TestGroup{}

	require.NoError(t, cfg.Validate())
}

func TestProjectConfigValidation_UndefinedImageSKUGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Images["vm-base"] = projectconfig.ImageConfig{
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{{Group: "multi-sku", SKUGroups: []string{"missing"}}},
		},
	}
	cfg.TestGroups["multi-sku"] = projectconfig.TestGroup{}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrUndefinedSKUGroup)
}

func TestProjectConfigValidation_EmptyOrWhitespaceSKUGroupRefRejected(t *testing.T) {
	for _, skuGroup := range []string{"", "   "} {
		cfg := projectconfig.NewProjectConfig()
		cfg.Images["vm-base"] = projectconfig.ImageConfig{
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{{Group: "multi-sku", SKUGroups: []string{skuGroup}}},
			},
		}
		cfg.TestGroups["multi-sku"] = projectconfig.TestGroup{}

		err := cfg.Validate()
		require.ErrorIsf(t, err, projectconfig.ErrInvalidSKUGroup, "sku-group %q", skuGroup)
		assert.Contains(t, err.Error(), "empty or whitespace-only")
	}
}

func TestProjectConfigValidation_SKUGroupArchMismatchRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["arm-perf"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchARM64,
		VMSizes: []string{"Standard_D4ps_v5"},
	}
	// An x86_64-only image cannot run an arm64 SKU group.
	cfg.Images["vm-base"] = projectconfig.ImageConfig{
		Architectures: []string{projectconfig.ImageArchitectureX86_64},
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{{Group: "multi-sku", SKUGroups: []string{"arm-perf"}}},
		},
	}
	cfg.TestGroups["multi-sku"] = projectconfig.TestGroup{}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrSKUGroupArchMismatch)
}

func TestProjectConfigValidation_SKUGroupArchAllowedOnUnrestrictedImage(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["amd-perf"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{"Standard_D4s_v5"},
	}
	cfg.SKUGroups["arm-perf"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchARM64,
		VMSizes: []string{"Standard_D4ps_v5"},
	}
	// No declared Architectures: the image is unrestricted, so a single test group
	// may reference both an amd64 and an arm64 SKU group (external orchestration
	// picks the matching group per build arch).
	cfg.Images["vm-base"] = projectconfig.ImageConfig{
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{{Group: "multi-sku", SKUGroups: []string{"amd-perf", "arm-perf"}}},
		},
	}
	cfg.TestGroups["multi-sku"] = projectconfig.TestGroup{}

	require.NoError(t, cfg.Validate())
}

func TestProjectConfigValidation_DuplicateVMSizeInSKUGroup(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{"Standard_D4s_v5", "Standard_D4s_v5"},
	}
	cfg.VMSKUs["Standard_D4s_v5"] = map[string]any{"vcpus": 4}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidSKUGroup)
}

func TestProjectConfigValidation_SKUGroupMissingArch(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		VMSizes: []string{"Standard_D4s_v5"},
	}
	cfg.VMSKUs["Standard_D4s_v5"] = map[string]any{"vcpus": 4}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidSKUGroup)
	assert.Contains(t, err.Error(), "arch")
}

func TestProjectConfigValidation_SKUGroupInvalidArch(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    "x86",
		VMSizes: []string{"Standard_D4s_v5"},
	}
	cfg.VMSKUs["Standard_D4s_v5"] = map[string]any{"vcpus": 4}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidSKUGroup)
	assert.Contains(t, err.Error(), "invalid arch")
}

func TestProjectConfigValidation_SKUGroupEmptyVMSizes(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	// VMSizes intentionally omitted; ProjectConfig.Validate does not dive into
	// SKUGroups via the struct validator, so this must be caught explicitly.
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{Arch: projectconfig.SKUArchAMD64}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidSKUGroup)
	assert.Contains(t, err.Error(), "at least one")
}

func TestProjectConfigValidation_SKUGroupWhitespaceVMSize(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{" Standard_D4s_v5 "},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrInvalidSKUGroup)
	assert.Contains(t, err.Error(), "surrounding whitespace")
}

func TestProjectConfigValidation_SKUGroupOnComponentRefRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{"Standard_D4s_v5"},
	}
	cfg.Components = map[string]projectconfig.ComponentConfig{
		"bash": {
			Tests: &projectconfig.ComponentTestsConfig{
				Tests: []projectconfig.TestRef{{Name: "smoke", SKUGroups: []string{"performance"}}},
			},
		},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrSKUGroupNotAllowed)
}

func TestProjectConfigValidation_EmptySKUGroupsOnComponentRefRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	// An explicit empty 'sku-groups = []' on a component ref must report the scope
	// error (sku-groups not allowed), not the empty-list error.
	cfg.Components = map[string]projectconfig.ComponentConfig{
		"bash": {
			Tests: &projectconfig.ComponentTestsConfig{
				Tests: []projectconfig.TestRef{{Name: "smoke", SKUGroups: []string{}}},
			},
		},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrSKUGroupNotAllowed)
}

func TestProjectConfigValidation_SKUGroupOnTestGroupMemberRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.SKUGroups["performance"] = projectconfig.SKUGroup{
		Arch:    projectconfig.SKUArchAMD64,
		VMSizes: []string{"Standard_D4s_v5"},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {Tests: []projectconfig.TestRef{{Name: "smoke", SKUGroups: []string{"performance"}}}},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrSKUGroupNotAllowed)
}

func TestProjectConfigValidation_EmptySKUGroupsOnTestGroupMemberRejected(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	// Explicit empty 'sku-groups = []' is still the field being set and is
	// forbidden on test-group members, not just a non-empty list.
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {Tests: []projectconfig.TestRef{{Name: "smoke", SKUGroups: []string{}}}},
	}

	err := cfg.Validate()
	require.ErrorIs(t, err, projectconfig.ErrSKUGroupNotAllowed)
}

func TestProjectConfigValidation_DuplicateTestViaNameAndGroupInImage(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"ssh-smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"bvt": {
			Tests: []projectconfig.TestRef{{Name: "ssh-smoke"}},
		},
	}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"vm-base": {
			Architectures: []string{"x86_64"},
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{
					{Name: "ssh-smoke"},
					{Group: "bvt"},
				},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
	assert.Contains(t, err.Error(), "duplicates")
	assert.Contains(t, err.Error(), "ssh-smoke")
	assert.Contains(t, err.Error(), "name=")
	assert.Contains(t, err.Error(), "group=")
	assert.Contains(t, err.Error(), "bvt")
}

func TestProjectConfigValidation_ContradictingImageCapabilities(t *testing.T) {
	trueVal := true

	cfg := projectconfig.NewProjectConfig()
	cfg.Images = map[string]projectconfig.ImageConfig{
		"vm-iso-installer": {
			Capabilities: projectconfig.ImageCapabilities{
				MachineBootable: &trueVal,
				InstallerMedia:  &trueVal,
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrContradictingImageCapabilities)
	assert.Contains(t, err.Error(), "vm-iso-installer")
	assert.Contains(t, err.Error(), "machine-bootable")
	assert.Contains(t, err.Error(), "installer-media")
}

func TestProjectConfigValidation_NonContradictingImageCapabilities(t *testing.T) {
	trueVal := true

	cfg := projectconfig.NewProjectConfig()
	cfg.Images = map[string]projectconfig.ImageConfig{
		"vm-base": {
			Architectures: []string{"x86_64"},
			Capabilities: projectconfig.ImageCapabilities{
				MachineBootable: &trueVal,
			},
			Properties: map[string]string{"openssl-fips-provider": "upstream"},
		},
		"container-base": {
			Architectures: []string{"x86_64"},
			Capabilities: projectconfig.ImageCapabilities{
				Container: &trueVal,
			},
			Properties: map[string]string{"openssl-fips-provider": "symcrypt"},
		},
		"wsl": {
			Architectures: []string{"x86_64"},
			Capabilities: projectconfig.ImageCapabilities{
				WSL: &trueVal,
			},
		},
		"vm-iso-installer": {
			Architectures: []string{"x86_64"},
			Capabilities: projectconfig.ImageCapabilities{
				InstallerMedia: &trueVal,
			},
		},
	}

	err := cfg.Validate()
	require.NoError(t, err)
}

func TestProjectConfigValidation_ImageArchitectures(t *testing.T) {
	tests := []struct {
		name          string
		architectures []string
		want          []string
		wantErr       string
	}{
		{
			name:          "explicit architectures",
			architectures: []string{projectconfig.ImageArchitectureX86_64},
			want:          []string{projectconfig.ImageArchitectureX86_64},
		},
		{
			name: "explicit multiple architectures",
			architectures: []string{
				projectconfig.ImageArchitectureX86_64,
				projectconfig.ImageArchitectureAarch64,
			},
			want: []string{
				projectconfig.ImageArchitectureX86_64,
				projectconfig.ImageArchitectureAarch64,
			},
		},
		{
			name: "missing architectures is unrestricted",
			want: nil,
		},
		{
			name:          "unsupported architecture",
			architectures: []string{"riscv64"},
			wantErr:       "unsupported architecture",
		},
		{
			name: "duplicate architecture",
			architectures: []string{
				projectconfig.ImageArchitectureX86_64,
				projectconfig.ImageArchitectureX86_64,
			},
			wantErr: "duplicate architecture",
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := projectconfig.NewProjectConfig()
			cfg.Images["test-image"] = projectconfig.ImageConfig{
				Architectures: testCase.architectures,
			}

			err := cfg.Validate()
			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)

			imageConfig := cfg.Images["test-image"]
			assert.Equal(t, testCase.want, imageConfig.Architectures)
		})
	}
}

func TestImageConfig_SupportsArchitecture(t *testing.T) {
	tests := []struct {
		name  string
		image projectconfig.ImageConfig
		arch  string
		want  bool
	}{
		{
			name:  "unrestricted image supports recognized architecture",
			image: projectconfig.ImageConfig{},
			arch:  projectconfig.ImageArchitectureAarch64,
			want:  true,
		},
		{
			name:  "unrestricted image rejects unrecognized architecture",
			image: projectconfig.ImageConfig{},
			arch:  "riscv64",
			want:  false,
		},
		{
			name:  "restricted image supports declared architecture",
			image: projectconfig.ImageConfig{Architectures: []string{projectconfig.ImageArchitectureX86_64}},
			arch:  projectconfig.ImageArchitectureX86_64,
			want:  true,
		},
		{
			name:  "restricted image rejects undeclared architecture",
			image: projectconfig.ImageConfig{Architectures: []string{projectconfig.ImageArchitectureX86_64}},
			arch:  projectconfig.ImageArchitectureAarch64,
			want:  false,
		},
		{
			name:  "restricted image rejects unrecognized architecture even if declared",
			image: projectconfig.ImageConfig{Architectures: []string{"riscv64"}},
			arch:  "riscv64",
			want:  false,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			assert.Equal(t, testCase.want, testCase.image.SupportsArchitecture(testCase.arch))
		})
	}
}

func TestArchMappingHelpers(t *testing.T) {
	// Forward: image architecture (x86_64/aarch64) -> SKU arch token (amd64/arm64).
	skuAMD, found := projectconfig.SKUArchForImageArchitecture(projectconfig.ImageArchitectureX86_64)
	require.True(t, found)
	assert.Equal(t, projectconfig.SKUArchAMD64, skuAMD)

	skuARM, found := projectconfig.SKUArchForImageArchitecture(projectconfig.ImageArchitectureAarch64)
	require.True(t, found)
	assert.Equal(t, projectconfig.SKUArchARM64, skuARM)

	_, found = projectconfig.SKUArchForImageArchitecture("riscv64")
	assert.False(t, found)

	// Reverse: SKU arch token -> image architecture.
	imgX86, found := projectconfig.ImageArchitectureForSKUArch(projectconfig.SKUArchAMD64)
	require.True(t, found)
	assert.Equal(t, projectconfig.ImageArchitectureX86_64, imgX86)

	imgArm, found := projectconfig.ImageArchitectureForSKUArch(projectconfig.SKUArchARM64)
	require.True(t, found)
	assert.Equal(t, projectconfig.ImageArchitectureAarch64, imgArm)

	_, found = projectconfig.ImageArchitectureForSKUArch("x86_64")
	assert.False(t, found)
}

func TestProjectConfigValidation_NewShapeTestsNoDeprecationWarning(t *testing.T) {
	var buf bytes.Buffer

	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))

	t.Cleanup(func() { slog.SetDefault(prev) })

	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"static-image-checks": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.Images = map[string]projectconfig.ImageConfig{
		"new-img": {
			Architectures: []string{"x86_64"},
			Tests: &projectconfig.ImageTestsConfig{
				Tests: []projectconfig.TestRef{{Name: "static-image-checks"}},
			},
		},
	}

	err := cfg.Validate()
	require.NoError(t, err)

	assert.NotContains(t, buf.String(), "deprecated")
}

func TestProjectConfigValidation_NestedTestGroupReferenceNotAllowed(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"smoke": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"a": {Tests: []projectconfig.TestRef{{Group: "b"}}},
		"b": {Tests: []projectconfig.TestRef{{Name: "smoke"}}},
	}

	err := cfg.Validate()
	require.Error(t, err)
	require.ErrorIs(t, err, projectconfig.ErrNestedTestGroupReference)
	assert.Contains(t, err.Error(), "is not allowed in [test-groups]")
}

func TestProjectConfigResolveImageTests_ExpandsGroups(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"static-image-checks": {
			Type:   "pytest",
			Pytest: map[string]any{"working-dir": "tests", "test-paths": []any{"test_smoke.py"}},
		},
		"functional_core": {Type: "lisa", Lisa: map[string]any{"criteria": map[string]any{"priority": []any{1}}}},
		"lisa_perf": {
			Type: "lisa",
			Lisa: map[string]any{"criteria": map[string]any{"area": "network", "category": "performance"}},
		},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"vm-base-functional":  {Tests: []projectconfig.TestRef{{Name: "functional_core"}}},
		"vm-base-performance": {Tests: []projectconfig.TestRef{{Name: "lisa_perf"}}},
	}

	imageCfg := &projectconfig.ImageConfig{
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{
				{Name: "static-image-checks"},
				{Group: "vm-base-functional"},
				{Group: "vm-base-performance"},
			},
		},
	}

	resolved, err := cfg.ResolveImageTests(imageCfg)
	require.NoError(t, err)
	require.Len(t, resolved, 3)
	assert.Equal(t, []string{"static-image-checks", "functional_core", "lisa_perf"}, []string{
		resolved[0].Name,
		resolved[1].Name,
		resolved[2].Name,
	})
}

func TestProjectConfigResolveImageTests_DedupesAcrossSKUGroups(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"multi-sku-boot": {Type: "lisa", Lisa: map[string]any{"criteria": map[string]any{"area": "boot"}}},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"multi-sku-tests": {Tests: []projectconfig.TestRef{{Name: "multi-sku-boot"}}},
	}

	// Same group referenced under two SKU groups (allowed by validation, fans out
	// externally). Local resolution must collapse it to a single ResolvedTest so
	// `azldev image test` does not run it twice.
	imageCfg := &projectconfig.ImageConfig{
		Tests: &projectconfig.ImageTestsConfig{
			Tests: []projectconfig.TestRef{
				{Group: "multi-sku-tests", SKUGroups: []string{"multi-sku-amd64", "multi-sku-arm64"}},
			},
		},
	}

	resolved, err := cfg.ResolveImageTests(imageCfg)
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	assert.Equal(t, "multi-sku-boot", resolved[0].Name)
}

func TestProjectConfigResolveComponentTests_ExpandsGroups(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"bash-fedora-shell": {Type: "tmt", Tmt: map[string]any{"plan": "/plans/shell"}},
	}
	cfg.TestGroups = map[string]projectconfig.TestGroup{
		"shell-tests": {Tests: []projectconfig.TestRef{{Name: "bash-fedora-shell"}}},
	}

	componentCfg := &projectconfig.ComponentConfig{
		Tests: &projectconfig.ComponentTestsConfig{
			Tests: []projectconfig.TestRef{{Group: "shell-tests"}},
		},
	}

	resolved, err := cfg.ResolveComponentTests(componentCfg)
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	assert.Equal(t, "bash-fedora-shell", resolved[0].Name)
	assert.Equal(t, "tmt", resolved[0].Definition.Type)
}

func TestProjectConfigResolveComponentTests_InlineTMT(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{"shared": {Type: "tmt", Tmt: map[string]any{}}}
	source := projectconfig.GitSourceConfig{
		GitURL: "https://example.org/bash.git",
		Ref:    "0123456789abcdef0123456789abcdef01234567",
	}
	component := &projectconfig.ComponentConfig{Name: "bash", Tests: &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "shared"}},
		Tmt: &projectconfig.ComponentTMTConfig{
			Kind:                 projectconfig.TestKindFunctional,
			RequiredCapabilities: []string{"network"}, Plan: "/plans/shell", Source: &source,
		},
	}}

	resolved, err := cfg.ResolveComponentTests(component)
	require.NoError(t, err)
	require.Equal(t, []projectconfig.ResolvedTest{
		{Name: "shared", Definition: cfg.Tests["shared"]},
		{Name: "bash", Definition: projectconfig.TestDefinition{
			Type: "tmt", Kind: projectconfig.TestKindFunctional,
			RequiredCapabilities: []string{"network"}, Tmt: map[string]any{
				"plan": "/plans/shell", "source": map[string]any{"git-url": source.GitURL, "ref": source.Ref},
			},
		}},
	}, resolved)
}

func TestProjectConfigResolveComponentTests_AllowsDistGitAndOneExternal(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"local": {Type: "tmt", Tmt: map[string]any{}},
		"remote": {
			Type: "tmt",
			Tmt: map[string]any{"source": map[string]any{
				"git-url": "repo", "ref": "0123456789012345678901234567890123456789",
			}},
		},
	}
	component := &projectconfig.ComponentConfig{Name: "bash", Tests: &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "local"}, {Name: "remote"}},
	}}

	resolved, err := cfg.ResolveComponentTests(component)
	require.NoError(t, err)
	require.Len(t, resolved, 2)
}

func TestProjectConfigResolveComponentTests_AllowsMultipleExternalTests(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	gitSource := map[string]any{"git-url": "repo", "ref": "0123456789012345678901234567890123456789"}
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"remote-one": {Type: "tmt", Tmt: map[string]any{"source": gitSource}},
		"remote-two": {Type: "tmt", Tmt: map[string]any{"source": gitSource}},
	}
	component := &projectconfig.ComponentConfig{Name: "bash", Tests: &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "remote-one"}, {Name: "remote-two"}},
	}}

	resolved, err := cfg.ResolveComponentTests(component)
	require.NoError(t, err)
	require.Len(t, resolved, 2)
}

func TestProjectConfigResolveComponentTests_AllowsInlineAndNamedExternalTests(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{
		"remote": {Type: "tmt", Tmt: map[string]any{"source": map[string]any{
			"git-url": "repo", "ref": "0123456789012345678901234567890123456789",
		}}},
	}
	component := &projectconfig.ComponentConfig{Name: "bash", Tests: &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "remote"}},
		Tmt: &projectconfig.ComponentTMTConfig{
			Source: &projectconfig.GitSourceConfig{
				GitURL: "other", Ref: "0123456789012345678901234567890123456789",
			},
		},
	}}

	resolved, err := cfg.ResolveComponentTests(component)
	require.NoError(t, err)
	require.Len(t, resolved, 2)
}

func TestProjectConfigResolveComponentTests_InlineTMTCapabilities(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()

	for _, testCase := range []struct{ name, field, wantJSON string }{
		{"absent", "", `{}`},
		{"empty", "required-capabilities = []", `{"requiredCapabilities":[]}`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			component := projectconfig.ComponentConfig{Name: "bash"}
			decoder := toml.NewDecoder(bytes.NewBufferString("[tests.tmt]\n" + testCase.field)).DisallowUnknownFields()
			require.NoError(t, decoder.Decode(&component))
			encoded, err := json.Marshal(component.Tests.Tmt)
			require.NoError(t, err)
			require.JSONEq(t, testCase.wantJSON, string(encoded))

			resolved, err := cfg.ResolveComponentTests(&component)
			require.NoError(t, err)
			require.Len(t, resolved, 1)
			require.Equal(t, "bash", resolved[0].Name)
			require.Equal(t, map[string]any{}, resolved[0].Definition.Tmt)
			encoded, err = json.Marshal(resolved[0].Definition)
			require.NoError(t, err)

			if testCase.field == "" {
				require.JSONEq(t, `{"type":"tmt"}`, string(encoded))
			} else {
				require.JSONEq(t, `{"type":"tmt","requiredCapabilities":[]}`, string(encoded))
			}
		})
	}
}

func TestProjectConfigResolveComponentTests_InvalidInlineTMT(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	for _, testCase := range []struct {
		name   string
		inline projectconfig.ComponentTMTConfig
		want   error
	}{
		{"kind", projectconfig.ComponentTMTConfig{Kind: "unknown"}, projectconfig.ErrUnknownTestKind},
		{"blank URL", projectconfig.ComponentTMTConfig{
			Source: &projectconfig.GitSourceConfig{GitURL: " "},
		}, projectconfig.ErrMissingTestField},
		{"missing ref", projectconfig.ComponentTMTConfig{
			Source: &projectconfig.GitSourceConfig{GitURL: "repo"},
		}, projectconfig.ErrMissingTestField},
		{"branch ref", projectconfig.ComponentTMTConfig{
			Source: &projectconfig.GitSourceConfig{GitURL: "repo", Ref: "main"},
		}, projectconfig.ErrInvalidGitRef},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			component := &projectconfig.ComponentConfig{
				Name: "bash", Tests: &projectconfig.ComponentTestsConfig{Tmt: &testCase.inline},
			}
			resolved, err := cfg.ResolveComponentTests(component)
			require.ErrorIs(t, err, testCase.want)
			require.Nil(t, resolved)
		})
	}
}

func TestProjectConfigResolveComponentTests_InlineTMTCollision(t *testing.T) {
	cfg := projectconfig.NewProjectConfig()
	cfg.Tests = map[string]projectconfig.TestDefinition{"bash": {Type: "tmt", Tmt: map[string]any{}}}

	cfg.TestGroups = map[string]projectconfig.TestGroup{"shell": {Tests: []projectconfig.TestRef{{Name: "bash"}}}}
	for _, ref := range []projectconfig.TestRef{{Name: "bash"}, {Group: "shell"}} {
		component := &projectconfig.ComponentConfig{Name: "bash", Tests: &projectconfig.ComponentTestsConfig{
			Tests: []projectconfig.TestRef{ref}, Tmt: &projectconfig.ComponentTMTConfig{},
		}}
		resolved, err := cfg.ResolveComponentTests(component)
		require.ErrorIs(t, err, projectconfig.ErrDuplicateTestRef)
		require.Nil(t, resolved)
	}
}

func TestProjectConfigFileValidation_DefaultProjectInfo(t *testing.T) {
	file := projectconfig.ConfigFile{
		Project: &projectconfig.ProjectInfo{},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_InvalidIncludePath(t *testing.T) {
	file := projectconfig.ConfigFile{
		Includes: []string{""},
	}
	assert.Error(t, file.Validate())
}

func TestProjectConfigFileValidation_ValidBuildCheckSkip(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				Build: projectconfig.ComponentBuildConfig{
					Check: projectconfig.CheckConfig{
						Skip:       true,
						SkipReason: "Tests require network access",
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_InvalidBuildCheckSkip(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				Build: projectconfig.ComponentBuildConfig{
					Check: projectconfig.CheckConfig{
						Skip: true,
						// Missing Reason
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reason")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_DuplicateSourceFileName(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/file"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{Filename: "source.tar.gz", Hash: "abc", HashType: fileutils.HashTypeSHA256, Origin: origin},
					{Filename: "another.tar.gz", Hash: "def", HashType: fileutils.HashTypeSHA256, Origin: origin},
					{Filename: "source.tar.gz", Hash: "ghi", HashType: fileutils.HashTypeSHA256, Origin: origin}, // duplicate
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate filename")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_UniqueSourceFileNames(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/file"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{Filename: "source.tar.gz", Hash: "abc", HashType: fileutils.HashTypeSHA256, Origin: origin},
					{Filename: "another.tar.gz", Hash: "def", HashType: fileutils.HashTypeSHA256, Origin: origin},
					{Filename: "patch.patch", Hash: "ghi", HashType: fileutils.HashTypeSHA256, Origin: origin},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_EmptySourceFiles(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_OverlayOriginMayOmitHash(t *testing.T) {
	file := projectconfig.ConfigFile{Components: map[string]projectconfig.ComponentConfig{
		"test-component": {
			SourceFiles: []projectconfig.SourceFileReference{{
				Filename:        "source.tar.gz",
				Origin:          projectconfig.Origin{Type: projectconfig.OriginTypeOverlay},
				ReplaceUpstream: true,
				ReplaceReason:   "Record an archive overlay hash",
			}},
		},
	}}

	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_MD5HashTypeDisallowed(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						HashType: fileutils.HashTypeMD5,
						Hash:     "abc123",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported hash type")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_SHA256HashTypeAllowed(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						HashType: fileutils.HashTypeSHA256,
						Hash:     "abc123",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"},
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_UnsupportedHashType(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						HashType: "sha128",
						Hash:     "abc123",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported hash type")
	assert.Contains(t, err.Error(), "sha128")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_HashWithoutHashType(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "hash value specified without hash type")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_ReplaceUpstreamRequiresReason(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename:        "source.tar.gz",
						Hash:            "abc123",
						HashType:        fileutils.HashTypeSHA256,
						Origin:          origin,
						ReplaceUpstream: true,
						// ReplaceReason intentionally empty.
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "replace-upstream = true")
	assert.Contains(t, err.Error(), "no 'replace-reason'")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_ReplaceReasonRequiresReplaceUpstream(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename:      "source.tar.gz",
						Hash:          "abc123",
						HashType:      fileutils.HashTypeSHA256,
						Origin:        origin,
						ReplaceReason: "stray reason without the flag",
						// ReplaceUpstream intentionally false.
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'replace-reason' is only valid when 'replace-upstream = true'")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_ReplaceUpstreamWithReasonAccepted(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename:        "source.tar.gz",
						Hash:            "abc123",
						HashType:        fileutils.HashTypeSHA256,
						Origin:          origin,
						ReplaceUpstream: true,
						ReplaceReason:   "patched to fix upstream regression",
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_ReplaceReasonWhitespaceOnlyRejected(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename:        "source.tar.gz",
						Hash:            "abc123",
						HashType:        fileutils.HashTypeSHA256,
						Origin:          origin,
						ReplaceUpstream: true,
						// Whitespace-only reason must be rejected just like an empty string;
						// it provides no auditable explanation for the override.
						ReplaceReason: "   \t  ",
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no 'replace-reason'")
	assert.Contains(t, err.Error(), "source.tar.gz")
}

// TestProjectConfigFileValidation_ReplaceReasonWhitespaceOnlyWithoutReplaceUpstreamRejected
// guards against silently accepting a whitespace-only 'replace-reason' when
// 'replace-upstream' is false: the user obviously meant to set the field, so
// surface the configuration mistake rather than letting it pass because the
// value happens to trim to empty.
func TestProjectConfigFileValidation_ReplaceReasonWhitespaceOnlyWithoutReplaceUpstreamRejected(t *testing.T) {
	origin := projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"}

	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						HashType: fileutils.HashTypeSHA256,
						Origin:   origin,
						// ReplaceUpstream intentionally false; a whitespace-only reason
						// must still trip the "reason set without replace-upstream" guard.
						ReplaceReason: "   \t  ",
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'replace-reason' is only valid when 'replace-upstream = true'")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_MissingOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						HashType: fileutils.HashTypeSHA256,
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing 'origin'")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_MissingHashWithOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://example.com/source.tar.gz"},
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestProjectConfigFileValidation_DownloadOriginMissingURI(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						HashType: fileutils.HashTypeSHA256,
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing 'uri'")
	assert.Contains(t, err.Error(), "source.tar.gz")
	assert.Contains(t, err.Error(), "test-component")
}

func TestProjectConfigFileValidation_DownloadOriginInvalidURI(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						HashType: fileutils.HashTypeSHA256,
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "not-a-uri"},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid 'uri'")
	assert.Contains(t, err.Error(), "missing a scheme")
}

func TestProjectConfigFileValidation_UnsupportedOriginType(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "source.tar.gz",
						Hash:     "abc123",
						HashType: fileutils.HashTypeSHA256,
						Origin:   projectconfig.Origin{Type: "ftp"},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported 'origin' type")
	assert.Contains(t, err.Error(), "ftp")
}

func TestProjectConfigFileValidation_PerComponentSnapshotDisallowed(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"test-component": {
				Spec: projectconfig.SpecSource{
					SourceType: projectconfig.SpecSourceTypeUpstream,
					UpstreamDistro: projectconfig.DistroReference{
						Snapshot: "2026-01-01T00:00:00Z",
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "snapshot")
	assert.Contains(t, err.Error(), "test-component")
}

// --- Custom origin source file validation ---

func TestValidateCustomSourceRef_ValidCustomOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Script: "gen.sh",
						},
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestValidateCustomSourceRef_MissingScript(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeCustom},
						// Script intentionally absent
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "script")
	assert.Contains(t, err.Error(), "gen.tar.gz")
	assert.Contains(t, err.Error(), "comp")
}

func TestValidateCustomSourceRef_ScriptOnDownloadOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "src.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeURI,
							Uri:    "https://example.com/src.tar.gz",
							Script: "gen.sh",
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'script'")
	assert.Contains(t, err.Error(), "custom")
}

func TestValidateCustomSourceRef_MockPackagesOnDownloadOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "src.tar.gz",
						Origin: projectconfig.Origin{
							Type:         projectconfig.OriginTypeURI,
							Uri:          "https://example.com/src.tar.gz",
							MockPackages: []string{"curl"},
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'mock-packages'")
	assert.Contains(t, err.Error(), "custom")
}

func TestValidateCustomSourceRef_UriOnCustomOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Uri:    "https://example.com/should-not-be-here",
							Script: "gen.sh",
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'uri'")
	assert.Contains(t, err.Error(), "custom")
}

func TestValidateCustomSourceRef_InvalidScriptFilename(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Script: "../../escape.sh", // path traversal attempt
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "script")
}

func TestValidateCustomSourceRef_ValidInputs(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Script: "gen.sh",
							Inputs: []string{"upstream.tar.gz", "fix.patch"},
						},
					},
				},
			},
		},
	}
	assert.NoError(t, file.Validate())
}

func TestValidateCustomSourceRef_DuplicateInputs(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Script: "gen.sh",
							Inputs: []string{"upstream.tar.gz", "upstream.tar.gz"},
						},
					},
				},
			},
		},
	}

	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate 'inputs' entry")
	assert.Contains(t, err.Error(), "upstream.tar.gz")
	assert.Contains(t, err.Error(), "gen.tar.gz")
	assert.Contains(t, err.Error(), "comp")
}

func TestValidateCustomSourceRef_InputsOnDownloadOrigin(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "src.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeURI,
							Uri:    "https://example.com/src.tar.gz",
							Inputs: []string{"other.tar.gz"},
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'inputs'")
	assert.Contains(t, err.Error(), "custom")
}

func TestValidateCustomSourceRef_InvalidInputFilename(t *testing.T) {
	file := projectconfig.ConfigFile{
		Components: map[string]projectconfig.ComponentConfig{
			"comp": {
				SourceFiles: []projectconfig.SourceFileReference{
					{
						Filename: "gen.tar.gz",
						Origin: projectconfig.Origin{
							Type:   projectconfig.OriginTypeCustom,
							Script: "gen.sh",
							Inputs: []string{"../escape.tar.gz"}, // path traversal attempt
						},
					},
				},
			},
		},
	}
	err := file.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "'inputs'")
	assert.Contains(t, err.Error(), "escape.tar.gz")
}
