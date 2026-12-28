// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package tmt

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const testRenderedSpecDir = "/project/specs/u/util-linux"

const (
	testProjectDir = "/project"
	testImagePath  = "/project/image.qcow2"
	testRPMPath    = "/project/component.rpm"
)

func TestDecodeTMTConfig(t *testing.T) {
	config, err := decodeTMTConfig(map[string]any{
		"source": map[string]any{
			"git-url": "https://example.test/tests.git",
			"ref":     "0123456789012345678901234567890123456789",
		},
		"plan": "/plans/all",
	})

	require.NoError(t, err)
	assert.Equal(t, "https://example.test/tests.git", config.Source.GitURL)
	assert.Equal(t, "/plans/all", config.Plan)
}

func TestDecodeTMTConfigAllowsMissingSourceAndPlan(t *testing.T) {
	config, err := decodeTMTConfig(map[string]any{})

	require.NoError(t, err)
	assert.Empty(t, config.Source.GitURL)
	assert.Empty(t, config.Plan)
}

func TestDecodeTMTConfigRejectsInvalidRefAndPlan(t *testing.T) {
	for name, test := range map[string]struct {
		config        map[string]any
		expectedError string
	}{
		"non-commit ref": {
			config: map[string]any{
				"source": map[string]any{
					"git-url": "https://example.test/tests.git",
					"ref":     "main",
				},
				"plan": "/plans/all",
			},
			expectedError: "'tmt.source'",
		},
		"relative plan": {
			config: map[string]any{
				"source": map[string]any{
					"git-url": "https://example.test/tests.git",
					"ref":     "0123456789012345678901234567890123456789",
				},
				"plan": "plans/all",
			},
			expectedError: "'tmt.plan'",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeTMTConfig(test.config)
			require.ErrorContains(t, err, test.expectedError)
		})
	}
}

func TestValidateTMTProvisionOptions(t *testing.T) {
	require.NoError(t, validateTMTProvisionOptions(ProvisionVirtual, "/images/azure.qcow2"))
	require.NoError(t, validateTMTProvisionOptions(tmtProvisionLocal, ""))
	require.ErrorContains(t, validateTMTProvisionOptions(tmtProvisionLocal, "/images/azure.qcow2"), "cannot be used")
	require.ErrorContains(t, validateTMTProvisionOptions("container", ""), "must be either")
}

func TestTMTInstallRequirementUsesProvisionerExtra(t *testing.T) {
	assert.Equal(t, "tmt[report-junit]", tmtInstallRequirement(tmtProvisionLocal))
	assert.Equal(t, "tmt[provision-virtual,report-junit]", tmtInstallRequirement(ProvisionVirtual))
	assert.Equal(t, "tmt[report-junit]", tmtInstallRequirement(ProvisionConnect))
}

func TestInstallTMTInheritsPipConfiguration(t *testing.T) {
	for name, index := range map[string]string{"pip.conf": "", "override": "https://packages.example.test/simple/"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PIP_CONFIG_FILE", "/custom/pip.conf")
			t.Setenv("PIP_INDEX_URL", index)
			t.Setenv("PIP_EXTRA_INDEX_URL", "https://extra.example.test/simple/")
			testEnv := testutils.NewTestEnv(t)

			var pip *exec.Cmd

			testEnv.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
				pip = cmd

				return nil
			}

			err := installTMT(testEnv.Env, "", "/venv/bin/python3", "/requirements.txt", "tmt")

			require.NoError(t, err)
			require.NotNil(t, pip)
			assert.Equal(t, []string{
				"/venv/bin/python3", "-m", "pip", "install", "--quiet",
				"--constraint", "/requirements.txt", "tmt",
			}, pip.Args)

			inherited := pip.Environ()
			assert.Contains(t, inherited, "PIP_CONFIG_FILE=/custom/pip.conf")
			assert.Contains(t, inherited, "PIP_INDEX_URL="+index)
			assert.Contains(t, inherited, "PIP_EXTRA_INDEX_URL=https://extra.example.test/simple/")
		})
	}
}

func TestRetryableTMTPipDiagnostics(t *testing.T) {
	for _, diagnostic := range []string{
		"ERROR: HTTP error 404 while getting package",
		"ERROR: 500 Server Error",
		"ERROR: 503 response",
		"ERROR: Too many 503 error responses",
		"ERROR: No matching distribution found for tmt",
	} {
		assert.True(t, retryableTMTPipDiagnostics(diagnostic), diagnostic)
	}

	assert.False(t, retryableTMTPipDiagnostics("ERROR: invalid requirement"))
	assert.False(t, retryableTMTPipDiagnostics("ERROR: invalid requirement: example==1.404.0"))
}

func TestInstallTMTRetriesTransientFailures(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		testEnv.Env.SetNetworkRetries(3)

		attempts := 0
		testEnv.CmdFactory.RunHandler = func(command *exec.Cmd) error {
			attempts++
			if attempts == 1 {
				_, err := command.Stderr.Write([]byte("ERROR: 503 Service Unavailable"))
				require.NoError(t, err)

				return errors.New("pip failed")
			}

			return nil
		}

		err := installTMT(testEnv.Env, "", "/venv/bin/python3", "/requirements.txt", "tmt")

		require.NoError(t, err)
		assert.Equal(t, 2, attempts)
	})
}

func TestInstallTMTStopsAtRetryLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		testEnv.Env.SetNetworkRetries(2)

		attempts := 0
		testEnv.CmdFactory.RunHandler = func(command *exec.Cmd) error {
			attempts++
			_, err := command.Stderr.Write([]byte("ERROR: HTTP 404 Not Found"))
			require.NoError(t, err)

			return errors.New("pip failed")
		}

		err := installTMT(testEnv.Env, "", "/venv/bin/python3", "/requirements.txt", "tmt")

		require.Error(t, err)
		require.ErrorContains(t, err, "operation failed after 2 attempt(s)")
		assert.Equal(t, 2, attempts)
	})
}

func TestInstallTMTDoesNotRetryOtherFailures(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	testEnv.Env.SetNetworkRetries(3)

	attempts := 0
	testEnv.CmdFactory.RunHandler = func(command *exec.Cmd) error {
		attempts++
		_, err := command.Stderr.Write([]byte("ERROR: invalid requirement: tmt["))
		require.NoError(t, err)

		return errors.New("pip failed")
	}

	err := installTMT(testEnv.Env, "", "/venv/bin/python3", "/requirements.txt", "tmt")

	require.Error(t, err)
	require.ErrorContains(t, err, "pip failed")
	assert.Equal(t, 1, attempts)
}

func TestInstallTMTCancellationStopsRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		testEnv.Env.SetNetworkRetries(3)

		ctx, cancel := context.WithCancel(t.Context())
		env := testEnv.Env.WithContext(ctx)

		attempts := 0
		testEnv.CmdFactory.RunHandler = func(command *exec.Cmd) error {
			attempts++
			_, err := command.Stderr.Write([]byte("ERROR: 503 Service Unavailable"))
			require.NoError(t, err)
			cancel()

			return errors.New("pip failed")
		}

		err := installTMT(env, "", "/venv/bin/python3", "/requirements.txt", "tmt")

		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 1, attempts)
	})
}

func TestSelectTMTTests(t *testing.T) {
	tests := []projectconfig.ResolvedTest{
		{Name: "tmt-one", Definition: projectconfig.TestDefinition{Type: "tmt"}},
		{Name: "lisa-one", Definition: projectconfig.TestDefinition{Type: "lisa"}},
		{Name: "tmt-two", Definition: projectconfig.TestDefinition{Type: "tmt"}},
	}

	assert.Equal(t, []projectconfig.ResolvedTest{tests[0], tests[2]}, selectTMTTests(tests, nil, ""))
	assert.Equal(t, []projectconfig.ResolvedTest{tests[2]},
		selectTMTTests(tests, []string{"tmt-two"}, ""))
}

func TestSelectTMTTestsBySource(t *testing.T) {
	tests := []projectconfig.ResolvedTest{
		{Name: "local", Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}}},
		{
			Name:       "remote",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{"source": map[string]any{}}},
		},
	}

	assert.Equal(t, []projectconfig.ResolvedTest{tests[0]}, selectTMTTests(tests, nil, TestSourceDistGit))
	assert.Equal(t, []projectconfig.ResolvedTest{tests[1]}, selectTMTTests(tests, nil, TestSourceExternal))
}

func TestInferComponentTestSource(t *testing.T) {
	distGit := projectconfig.ResolvedTest{Name: "local", Definition: projectconfig.TestDefinition{Type: "tmt"}}
	external := projectconfig.ResolvedTest{
		Name:       "remote",
		Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{"source": map[string]any{}}},
	}
	mixed := []projectconfig.ResolvedTest{distGit, external}

	tests := []struct {
		name      string
		all       []projectconfig.ResolvedTest
		selected  []projectconfig.ResolvedTest
		sourceDir string
		want      TestSource
		warn      bool
	}{
		{name: "dist-git only", all: []projectconfig.ResolvedTest{distGit}, want: TestSourceDistGit},
		{name: "external only", all: []projectconfig.ResolvedTest{external}, want: TestSourceExternal},
		{
			name: "selected external", all: mixed,
			selected: []projectconfig.ResolvedTest{external}, want: TestSourceExternal, warn: true,
		},
		{name: "mixed with source dir", all: mixed, sourceDir: "/source", want: TestSourceDistGit, warn: true},
		{name: "mixed without source dir", all: mixed, want: TestSourceExternal, warn: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer

			previous := slog.Default()

			slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })

			got := inferComponentTestSource("bash", test.all, test.selected, test.sourceDir)

			assert.Equal(t, test.want, got)
			assert.Equal(t, test.warn,
				strings.Contains(output.String(), "both dist-git and external"))
		})
	}
}

func TestValidateTMTTestName(t *testing.T) {
	for _, name := range []string{"tmt-buildah", "nodejs22-tier1", ".metadata"} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, validateTMTTestName(name))
		})
	}

	for _, name := range []string{"", ".", "..", "../outside", "nested/test", `nested\test`, "/outside"} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, validateTMTTestName(name), "must be a simple name")
		})
	}
}

func TestFlattenHardwareConstraints(t *testing.T) {
	constraints, err := flattenHardwareConstraints("", map[string]any{
		"memory": ">= 16 GB",
		"cpu": map[string]any{
			"cores":   ">= 4",
			"threads": ">=8",
		},
		"disk": []any{
			map[string]any{"size": ">= 512 GB"},
		},
	})

	require.NoError(t, err)
	assert.Equal(t, []string{
		"cpu.cores >= 4",
		"cpu.threads >=8",
		"disk[0].size >= 512 GB",
		"memory >= 16 GB",
	}, constraints)
}

func TestFlattenHardwareConstraintsRejectsBooleanGroups(t *testing.T) {
	_, err := flattenHardwareConstraints("", map[string]any{
		"and": []any{map[string]any{"memory": ">= 16 GB"}},
	})

	require.ErrorContains(t, err, "cannot be safely overridden")
}

func TestExportedPlanProvisionDryRunSkipsPlanExport(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	dryRunOptions := azldev.NewEnvOptions()
	dryRunOptions.ProjectDir = testProjectDir
	dryRunOptions.Config = testEnv.Config
	dryRunOptions.DryRunnable = azldev.NewAppDryRunnable(true)
	dryRunOptions.EventListener = testEnv.EventListener
	dryRunOptions.Interfaces = testEnv.TestInterfaces
	dryRunEnv := azldev.NewEnv(t.Context(), dryRunOptions)

	called := false
	testEnv.CmdFactory.RunAndGetOutputHandler = func(*exec.Cmd) (string, error) {
		called = true

		return "", errors.New("plan export must not run during dry-run")
	}

	provision, err := exportedPlanProvision(
		dryRunEnv, "/work/repo", "/work/tmt", "/plans/smoke", "",
	)

	require.NoError(t, err)
	assert.False(t, called)
	assert.Empty(t, provision)
}

func TestAbsoluteProjectPath(t *testing.T) {
	path, err := absoluteProjectPath("/projects/azurelinux", "base/out/image.qcow2")

	require.NoError(t, err)
	assert.Equal(t, "/projects/azurelinux/base/out/image.qcow2", path)
}

func TestResolveTMTImagePath(t *testing.T) {
	t.Run("accepts a regular file", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		require.NoError(t, fileutils.WriteFile(
			testEnv.TestFS, "/project/out/image.qcow2", []byte("qcow2"), fileperms.PrivateFile,
		))

		imagePath, err := resolveTMTImagePath(testEnv.Env, ProvisionVirtual, "out/image.qcow2")

		require.NoError(t, err)
		assert.Equal(t, "/project/out/image.qcow2", imagePath)
	})

	t.Run("rejects a directory", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		require.NoError(t, testEnv.TestFS.MkdirAll("/project/out/image.qcow2", fileperms.PublicDir))

		_, err := resolveTMTImagePath(testEnv.Env, ProvisionVirtual, "out/image.qcow2")

		require.ErrorContains(t, err, "must be a regular file")
	})

	t.Run("rejects a missing path", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)

		_, err := resolveTMTImagePath(testEnv.Env, ProvisionVirtual, "out/image.qcow2")

		require.ErrorIs(t, err, fs.ErrNotExist)
	})

	t.Run("local provisioner ignores the image path", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)

		imagePath, err := resolveTMTImagePath(testEnv.Env, tmtProvisionLocal, "")

		require.NoError(t, err)
		assert.Empty(t, imagePath)
	})
}

func TestAbsoluteRegularFilesExpandsGlobsInSortedOrder(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)

	for _, rpm := range []string{"z-last.rpm", "a-first.rpm"} {
		path := filepath.Join("/project/out", rpm)
		require.NoError(t, fileutils.WriteFile(testEnv.TestFS, path, []byte("rpm"), fileperms.PrivateFile))
	}

	paths, err := absoluteRegularFiles(testEnv.Env, []string{"out/*.rpm"}, "rpm")

	require.NoError(t, err)
	assert.Equal(t, []string{"/project/out/a-first.rpm", "/project/out/z-last.rpm"}, paths)
}

func TestComponentTMTWorkDirDefaultsToProjectWorkDir(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	require.NoError(t, testEnv.TestOSEnv.Chdir("/artifacts"))

	workDir, err := componentTMTWorkDir(testEnv.Env, "")

	require.NoError(t, err)
	assert.Equal(t, "/work/tmt", workDir)
}

func TestComponentTMTWorkDirFallsBackToCurrentDirectory(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	require.NoError(t, testEnv.TestOSEnv.Chdir("/artifacts"))

	config := *testEnv.Config
	config.Project.WorkDir = ""
	options := azldev.NewEnvOptions()
	options.ProjectDir = testProjectDir
	options.Config = &config
	options.DryRunnable = testEnv.DryRunnable
	options.EventListener = testEnv.EventListener
	options.Interfaces = testEnv.TestInterfaces
	env := azldev.NewEnv(t.Context(), options)

	workDir, err := componentTMTWorkDir(env, "")

	require.NoError(t, err)
	assert.Equal(t, "/artifacts", workDir)
}

func TestPrepareTMTEnvironmentDryRunAvoidsFilesystemChanges(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	dryRunOptions := azldev.NewEnvOptions()
	dryRunOptions.ProjectDir = testProjectDir
	dryRunOptions.Config = testEnv.Config
	dryRunOptions.DryRunnable = azldev.NewAppDryRunnable(true)
	dryRunOptions.EventListener = testEnv.EventListener
	dryRunOptions.Interfaces = testEnv.TestInterfaces
	dryRunEnv := azldev.NewEnv(t.Context(), dryRunOptions)

	workDir, tmtProgramPath, err := prepareTMTEnvironment(dryRunEnv, "artifacts", ProvisionVirtual, false, "")

	require.NoError(t, err)
	assert.Equal(t, "/project/artifacts", workDir)
	assert.Equal(t, "/project/artifacts/tmt/venv/bin/tmt", tmtProgramPath)

	_, err = testEnv.TestFS.Stat(workDir)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestResolveSourceRunDir(t *testing.T) {
	t.Run("returns the source dir when an fmf root is present", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		sourceDir := testRenderedSpecDir
		require.NoError(t, fileutils.WriteFile(
			testEnv.TestFS, filepath.Join(sourceDir, ".fmf", "version"), []byte("1\n"), fileperms.PrivateFile,
		))

		runDir, err := resolveSourceRunDir(testEnv.Env, sourceDir)

		require.NoError(t, err)
		assert.Equal(t, sourceDir, runDir)
	})

	t.Run("rejects a source dir without an fmf root", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		sourceDir := testRenderedSpecDir
		require.NoError(t, testEnv.TestFS.MkdirAll(sourceDir, fileperms.PublicDir))

		_, err := resolveSourceRunDir(testEnv.Env, sourceDir)

		require.ErrorContains(t, err, "no fmf metadata")
		assert.ErrorContains(t, err, "skip-file-filter")
	})

	t.Run("rejects a non-regular fmf version marker", func(t *testing.T) {
		testEnv := testutils.NewTestEnv(t)
		sourceDir := testRenderedSpecDir
		require.NoError(t, testEnv.TestFS.MkdirAll(filepath.Join(sourceDir, ".fmf", "version"), fileperms.PublicDir))

		_, err := resolveSourceRunDir(testEnv.Env, sourceDir)

		require.ErrorContains(t, err, "must be a regular file")
	})
}

func TestRunOneTMTTestFromSourceDirDoesNotClone(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)

	sourceDir := testRenderedSpecDir
	require.NoError(t, fileutils.WriteFile(
		testEnv.TestFS, filepath.Join(sourceDir, ".fmf", "version"), []byte("1\n"), fileperms.PrivateFile,
	))

	test := projectconfig.ResolvedTest{
		Name: "tmt-util-linux-ci",
		Definition: projectconfig.TestDefinition{
			Type: "tmt",
			Tmt: map[string]any{
				"plan": "/plans/ci",
			},
		},
	}

	settings := tmtRunSettings{
		WorkDir:        "/project/work",
		TMTProgramPath: "/project/work/tmt/venv/bin/tmt",
		Provision:      tmtProvisionLocal,
		SourceDir:      sourceDir,
	}

	require.NoError(t, runOneTMTTest(testEnv.Env, test, settings, &azldev.TestRunResult{}))

	ranTMT := false

	for _, args := range testEnv.CommandsExecuted {
		require.NotEmpty(t, args)
		assert.NotEqual(t, "git", filepath.Base(args[0]),
			"--source-dir must not invoke git, but ran: %v", args)

		if filepath.Base(args[0]) == tmtProgram {
			ranTMT = true
		}
	}

	assert.True(t, ranTMT, "expected the tmt run command to be invoked from the source dir")
}

// TestRunOneTMTTestFromSourceDirWithNoCatalogEntryAutoDiscoversPlan mirrors the
// real scenario of running 'azldev component test <pkg> --source-dir <prep-sources
// output> --provision local --rpm <built-rpm>' against a component with no
// catalog [tests.X] entry at all and no --plan: resolveComponentTMTTests
// synthesizes the test, and the resulting tmt invocation omits --name so tmt
// discovers and runs every enabled plan in the prepared source tree.
func TestRunOneTMTTestFromSourceDirWithNoCatalogEntryAutoDiscoversPlan(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)

	sourceDir := testRenderedSpecDir
	require.NoError(t, fileutils.WriteFile(
		testEnv.TestFS, filepath.Join(sourceDir, ".fmf", "version"), []byte("1\n"), fileperms.PrivateFile,
	))

	// No 'source' and no 'plan': exactly what resolveComponentTMTTests
	// synthesizes for a component with no catalog entry and no --plan.
	test := projectconfig.ResolvedTest{
		Name:       "hostname",
		Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{"plan": ""}},
	}

	settings := tmtRunSettings{
		WorkDir:        "/project/work",
		TMTProgramPath: "/project/work/tmt/venv/bin/tmt",
		Provision:      tmtProvisionLocal,
		SourceDir:      sourceDir,
	}

	require.NoError(t, runOneTMTTest(testEnv.Env, test, settings, &azldev.TestRunResult{}))

	var tmtArgs []string

	for _, args := range testEnv.CommandsExecuted {
		require.NotEmpty(t, args)
		assert.NotEqual(t, "git", filepath.Base(args[0]), "must not invoke git, but ran: %v", args)

		if filepath.Base(args[0]) == tmtProgram {
			tmtArgs = args[1:]
		}
	}

	require.NotNil(t, tmtArgs, "expected the tmt run command to be invoked")
	// No --name between 'plan' and 'provision': tmt discovers and runs every
	// enabled plan on its own. (The unrelated 'prepare --insert ... --name
	// azldev-candidate-rpms' step further along still has its own --name.)
	planIndex := slices.Index(tmtArgs, "plan")
	require.GreaterOrEqual(t, planIndex, 0, "expected a 'plan' step, got: %v", tmtArgs)
	assert.Equal(t, "provision", tmtArgs[planIndex+1], "no --name should follow 'plan', got: %v", tmtArgs)
}

const testTMTComponentName = "hostname"

func TestUnmappedLocalSourceRunsExplicitPlan(t *testing.T) {
	testEnv := newTMTTestEnv(t, nil)
	sourceDir := "/project/manual-tests"
	require.NoError(t, fileutils.WriteFile(
		testEnv.TestFS, filepath.Join(sourceDir, ".fmf", "version"), []byte("1\n"), fileperms.PrivateFile,
	))
	resolved, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, nil, sourceDir, "/plans/smoke", "")
	require.NoError(t, err)
	require.Len(t, resolved, 1)
	require.NoError(t, preflightTMTTests(resolved, sourceDir, tmtProvisionLocal))
	require.NoError(t, runOneTMTTest(testEnv.Env, resolved[0], tmtRunSettings{
		WorkDir: "/project/work", TMTProgramPath: tmtProgram, Provision: tmtProvisionLocal, SourceDir: sourceDir,
	}, &azldev.TestRunResult{}))

	var tmtArgs []string

	for _, args := range testEnv.CommandsExecuted {
		require.NotEmpty(t, args)
		require.NotEqual(t, "git", filepath.Base(args[0]))

		if filepath.Base(args[0]) == tmtProgram {
			tmtArgs = args[1:]
		}
	}

	planIndex := slices.Index(tmtArgs, "plan")
	require.GreaterOrEqual(t, planIndex, 0)
	require.GreaterOrEqual(t, len(tmtArgs), planIndex+3)
	assert.Equal(t, []string{"--name", "^/plans/smoke$"}, tmtArgs[planIndex+1:planIndex+3])
}

// newTMTTestEnv builds a test env with a single local-spec component (so
// component resolution doesn't require a lock file). If tests is non-nil, the
// component is given a '[component.tests]' reference to it; otherwise the
// component has no catalog tests at all.
func newTMTTestEnv(t *testing.T, tests *projectconfig.ComponentTestsConfig) *testutils.TestEnv {
	t.Helper()

	testEnv := testutils.NewTestEnv(t)
	testEnv.Config.Components[testTMTComponentName] = projectconfig.ComponentConfig{
		Name: testTMTComponentName,
		Spec: projectconfig.SpecSource{
			SourceType: projectconfig.SpecSourceTypeLocal,
			Path:       "/project/" + testTMTComponentName + ".spec",
		},
		Tests: tests,
	}

	return testEnv
}

func TestEffectiveSourceDir(t *testing.T) {
	t.Run("returns an absolute --source-dir unchanged when --from-spec is not set", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)

		sourceDir, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{
			SourceDir: "/project/source",
		})

		require.NoError(t, err)
		assert.Equal(t, "/project/source", sourceDir)
	})

	t.Run("resolves a relative --source-dir against the project directory", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)

		sourceDir, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{
			SourceDir: "prepared/pkg",
		})

		require.NoError(t, err)
		assert.Equal(t, filepath.Join(testEnv.Env.ProjectDir(), "prepared/pkg"), sourceDir)
	})

	t.Run("leaves --source-dir empty when neither flag is set", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)

		sourceDir, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{})

		require.NoError(t, err)
		assert.Empty(t, sourceDir)
	})

	t.Run("deprecated --from-spec resolves the component's rendered spec dir", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)
		testEnv.Config.Project.RenderedSpecsDir = "/project/specs"

		sourceDir, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{
			FromSpec: true,
		})

		require.NoError(t, err)
		assert.Equal(t, "/project/specs/h/hostname", sourceDir)
	})

	t.Run("rejects --from-spec combined with --source-dir", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)
		testEnv.Config.Project.RenderedSpecsDir = "/project/specs"

		_, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{
			FromSpec:  true,
			SourceDir: "/project/source",
		})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "deprecated")
		assert.Contains(t, err.Error(), "--source-dir")
	})

	t.Run("rejects --from-spec when rendered-specs-dir is not configured", func(t *testing.T) {
		testEnv := newTMTTestEnv(t, nil)
		// Project.RenderedSpecsDir intentionally left unset.

		_, err := effectiveSourceDir(testEnv.Env, testTMTComponentName, &Options{FromSpec: true})

		require.Error(t, err)
		assert.Contains(t, err.Error(), "rendered-specs-dir")
	})
}

func TestResolveComponentTMTTestsSynthesizesAdHocTestWithNoCatalogEntry(t *testing.T) {
	testEnv := newTMTTestEnv(t, nil)

	for _, plan := range []string{"", "/plans/smoke"} {
		t.Run(plan, func(t *testing.T) {
			resolved, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, nil, "/project/source", plan, "")

			require.NoError(t, err)
			require.Len(t, resolved, 1)
			assert.Equal(t, testTMTComponentName, resolved[0].Name)
			assert.Equal(t, "tmt", resolved[0].Definition.Type)
			assert.Equal(t, plan, resolved[0].Definition.Tmt["plan"])
		})
	}
}

func TestResolveComponentTMTTestsRejectsNoCatalogEntryWithoutSourceDir(t *testing.T) {
	testEnv := newTMTTestEnv(t, nil)

	_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, nil, "" /*sourceDir*/, "", "")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no TMT tests in the catalog")
	assert.Contains(t, err.Error(), "--source-dir")
}

func TestResolveComponentTMTTestsDoesNotSynthesizeWhenSelectorMatchesNoCatalogTest(t *testing.T) {
	testEnv := newTMTTestEnv(t, &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "ci"}},
	})
	testEnv.Config.Tests["ci"] = projectconfig.TestDefinition{
		Type: "tmt",
		Tmt:  map[string]any{"plan": "/plans/ci"},
	}

	// A typo'd --test selector must be reported as an error, not silently
	// synthesize a new ad-hoc test and run every discovered plan.
	_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, []string{"typo"}, "/project/source", "", "")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no selected TMT tests")
}

func TestResolveComponentTMTTestsDoesNotSynthesizeWhenSelectorMatchesWithNoCatalogEntryAtAll(t *testing.T) {
	// No '[component.tests]' entry at all, unlike the sibling test above.
	testEnv := newTMTTestEnv(t, nil)

	// An unmatched --test selector must still error, even when the component
	// has zero catalog tmt tests to begin with (not just a non-matching one).
	_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, []string{"typo"}, "/project/source", "", "")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "no selected TMT tests")
}

func TestResolveComponentTMTTestsDoesNotSynthesizeWhenExplicitSourceHasNoMatch(t *testing.T) {
	testEnv := newTMTTestEnv(t, &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "remote"}},
	})
	testEnv.Config.Tests["remote"] = projectconfig.TestDefinition{
		Type: "tmt",
		Tmt:  map[string]any{"plan": "/plans/local"},
	}

	_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, nil, "/project/source", "", TestSourceExternal)

	require.ErrorContains(t, err, "no selected TMT tests")
}

func TestResolveComponentTMTTestsRejectsMultipleMappings(t *testing.T) {
	testEnv := newTMTTestEnv(t, &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "local"}, {Name: "remote"}},
	})
	testEnv.Config.Tests["local"] = projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}}
	testEnv.Config.Tests["remote"] = projectconfig.TestDefinition{
		Type: "tmt",
		Tmt: map[string]any{"source": map[string]any{
			"git-url": "https://example.test/tests.git",
			"ref":     "0123456789012345678901234567890123456789",
		}},
	}

	for _, source := range []TestSource{"", TestSourceExternal, TestSourceDistGit} {
		t.Run(string(source), func(t *testing.T) {
			_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName,
				[]string{"local", "remote"}, "", "", source)

			require.ErrorContains(t, err, "at most one TMT mapping")
		})
	}

	for _, source := range []TestSource{TestSourceExternal, TestSourceDistGit} {
		t.Run("category-only-"+string(source), func(t *testing.T) {
			_, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, nil, "", "", source)

			require.ErrorContains(t, err, "at most one TMT mapping")
		})
	}
}

func TestResolveComponentTMTTestsReturnsMatchedCatalogTest(t *testing.T) {
	testEnv := newTMTTestEnv(t, &projectconfig.ComponentTestsConfig{
		Tests: []projectconfig.TestRef{{Name: "ci"}},
	})
	testEnv.Config.Tests["ci"] = projectconfig.TestDefinition{
		Type: "tmt",
		Tmt:  map[string]any{"plan": "/plans/ci"},
	}

	resolved, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName, []string{"ci"}, "", "", "")

	require.NoError(t, err)
	require.Len(t, resolved, 1)
	assert.Equal(t, "ci", resolved[0].Name)
	assert.Equal(t, "/plans/ci", resolved[0].Definition.Tmt["plan"])
}

func TestInlineComponentTMTSelection(t *testing.T) {
	const plan = "/plans/smoke.v2"

	external := &projectconfig.GitSourceConfig{
		GitURL: "https://example.test/tests.git",
		Ref:    "0123456789012345678901234567890123456789",
	}
	for _, testCase := range []struct {
		name      string
		config    projectconfig.ComponentTMTConfig
		sourceDir string
	}{
		{"dist-git configured plan", projectconfig.ComponentTMTConfig{Plan: plan}, testRenderedSpecDir},
		{"dist-git all plans", projectconfig.ComponentTMTConfig{}, testRenderedSpecDir},
		{"external configured plan", projectconfig.ComponentTMTConfig{Source: external, Plan: plan}, ""},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			testEnv := newTMTTestEnv(t, &projectconfig.ComponentTestsConfig{Tmt: &testCase.config})
			resolved, err := resolveComponentTMTTests(testEnv.Env, testTMTComponentName,
				[]string{testTMTComponentName}, testCase.sourceDir, "", "")
			require.NoError(t, err)
			require.Len(t, resolved, 1)
			require.Equal(t, testTMTComponentName, resolved[0].Name)
			require.NoError(t, preflightTMTTests(resolved, testCase.sourceDir, tmtProvisionLocal))

			settings := tmtRunSettings{
				WorkDir: "/project/work", TMTProgramPath: tmtProgram,
				Provision: tmtProvisionLocal, SourceDir: testCase.sourceDir,
			}
			runDir := testCase.sourceDir

			var wantGit [][]string

			if testCase.sourceDir != "" {
				require.ErrorContains(t, preflightTMTTests(resolved, "", tmtProvisionLocal), "--source-dir")
				require.NoError(t, fileutils.WriteFile(testEnv.TestFS, filepath.Join(runDir, ".fmf", "version"),
					[]byte("1\n"), fileperms.PrivateFile))
			} else {
				runDir = filepath.Join(settings.WorkDir, "repo")
				wantGit = [][]string{{"clone", "--no-checkout", external.GitURL, runDir}, {"checkout", "--detach", external.Ref}}
			}

			var (
				gitArgs   [][]string
				planSteps [][]string
			)

			testEnv.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
				switch filepath.Base(cmd.Args[0]) {
				case "git":
					gitArgs = append(gitArgs, cmd.Args[1:])
				case tmtProgram:
					assert.Equal(t, runDir, cmd.Dir)
					start, end := slices.Index(cmd.Args, "plan"), slices.Index(cmd.Args, "provision")
					require.NotEqual(t, -1, start)
					require.Greater(t, end, start)
					planSteps = append(planSteps, cmd.Args[start:end])
				}

				return nil
			}
			require.NoError(t, runOneTMTTest(testEnv.Env, resolved[0], settings, &azldev.TestRunResult{}))
			assert.Equal(t, wantGit, gitArgs)

			wantPlan := []string{"plan"}
			if testCase.config.Plan != "" {
				wantPlan = append(wantPlan, "--name", `^/plans/smoke\.v2$`)
			}

			assert.Equal(t, [][]string{wantPlan}, planSteps)
		})
	}
}

func TestPreflightTMTTests(t *testing.T) {
	t.Run("passes a test with a catalog source and no plan under local provisioning", func(t *testing.T) {
		resolved := []projectconfig.ResolvedTest{{
			Name: "ci",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{
				"source": map[string]any{
					"git-url": "https://example.test/tests.git",
					"ref":     "0123456789012345678901234567890123456789",
				},
			}},
		}}

		require.NoError(t, preflightTMTTests(resolved, "" /*sourceDir*/, tmtProvisionLocal))
	})

	t.Run("allows an external catalog test with --source-dir override", func(t *testing.T) {
		resolved := []projectconfig.ResolvedTest{{
			Name: "external",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{
				"source": map[string]any{
					"git-url": "https://example.test/tests.git",
					"ref":     "0123456789012345678901234567890123456789",
				},
			}},
		}}

		require.NoError(t, preflightTMTTests(resolved, "/project/dist-git", tmtProvisionLocal))
	})

	t.Run("rejects a missing tmt.source when --source-dir is not set", func(t *testing.T) {
		resolved := []projectconfig.ResolvedTest{{
			Name:       "ci",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}},
		}}

		err := preflightTMTTests(resolved, "" /*sourceDir*/, tmtProvisionLocal)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "'tmt.source'")
		assert.Contains(t, err.Error(), "--source-dir")
	})

	t.Run("allows a missing tmt.source when --source-dir is set", func(t *testing.T) {
		resolved := []projectconfig.ResolvedTest{{
			Name:       "ci",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}},
		}}

		require.NoError(t, preflightTMTTests(resolved, "/project/source", tmtProvisionLocal))
	})

	t.Run("rejects a missing plan under --provision virtual", func(t *testing.T) {
		resolved := []projectconfig.ResolvedTest{{
			Name:       "ci",
			Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{}},
		}}

		err := preflightTMTTests(resolved, "/project/source", ProvisionVirtual)

		require.Error(t, err)
		assert.Contains(t, err.Error(), "'tmt.plan'")
		assert.Contains(t, err.Error(), "--provision virtual")
	})
}

func TestDirsOverlap(t *testing.T) {
	for name, test := range map[string]struct {
		a        string
		b        string
		expected bool
	}{
		"identical paths":             {"/project/source", "/project/source", true},
		"b nested under a":            {"/project/source", "/project/source/nested", true},
		"a nested under b":            {"/project/source/nested", "/project/source", true},
		"project root contains work":  {testProjectDir, "/project/work", true},
		"unrelated sibling paths":     {"/project/source", "/project/work", false},
		"similar but distinct prefix": {"/project/source", "/project/source-other", false},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, dirsOverlap(test.a, test.b))
		})
	}
}

func TestExecuteComponentTMTTestsUsesFreshMetadataRepositories(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	testEnv.CmdFactory.RegisterCommandInSearchPath("python3")
	testEnv.CmdFactory.RegisterCommandInSearchPath("git")

	var repositories []string

	testEnv.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
		if filepath.Base(cmd.Args[0]) == "git" && len(cmd.Args) > 1 && cmd.Args[1] == "clone" {
			repoDir := cmd.Args[len(cmd.Args)-1]
			_, err := testEnv.TestFS.Stat(repoDir)
			require.ErrorIs(t, err, fs.ErrNotExist)
			require.NoError(t, testEnv.TestFS.MkdirAll(repoDir, fileperms.PublicDir))
			require.NoError(t, fileutils.WriteFile(
				testEnv.TestFS, filepath.Join(repoDir, "metadata"), []byte("retained"), fileperms.PrivateFile,
			))
			repositories = append(repositories, repoDir)
		}

		return nil
	}

	tests := []projectconfig.ResolvedTest{{
		Name: "ci",
		Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: map[string]any{
			"source": map[string]any{
				"git-url": "https://example.test/tests.git",
				"ref":     "0123456789012345678901234567890123456789",
			},
		}},
	}}

	roots := make([]string, 0, 2)

	for range 2 {
		results, err := executeComponentTMTTests(testEnv.Env, "/work", tests, tmtRunSettings{Provision: tmtProvisionLocal})
		require.NoError(t, err)
		require.Len(t, results, 1)
		roots = append(roots, results[0].ArtifactDir)
	}

	require.Len(t, repositories, 2)
	assert.NotEqual(t, roots[0], roots[1])

	for i, root := range roots {
		assert.Equal(t, filepath.Join(root, "001-ci", "repo"), repositories[i])
		data, err := fileutils.ReadFile(testEnv.TestFS, filepath.Join(repositories[i], "metadata"))
		require.NoError(t, err)
		assert.Equal(t, "retained", string(data))
	}
}

func TestRunHostCommandOutputIncludesStderr(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	testEnv.CmdFactory.RunAndGetOutputHandler = func(command *exec.Cmd) (string, error) {
		require.NotNil(t, command.Stderr)
		_, err := command.Stderr.Write([]byte("tmt export diagnostic"))
		require.NoError(t, err)

		return "", errors.New("command failed")
	}

	_, err := runHostCommandOutput(testEnv.Env, "/project/setup.log", testProjectDir, tmtProgram, "plan", "export")

	require.Error(t, err)

	log, readErr := fileutils.ReadFile(testEnv.TestFS, "/project/setup.log")
	require.NoError(t, readErr)
	assert.Contains(t, string(log), "tmt export diagnostic")
	require.ErrorContains(t, err, "command failed")
}

func TestRunHostCommandOutputOmitsEmptyStderr(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	testEnv.CmdFactory.RunAndGetOutputHandler = func(*exec.Cmd) (string, error) {
		return "", errors.New("command failed")
	}

	_, err := runHostCommandOutput(testEnv.Env, "", testProjectDir, tmtProgram, "plan", "export")

	require.ErrorContains(t, err, "command failed")
}

func TestComponentTMTArgsPreservesNativePlanSteps(t *testing.T) {
	args := componentTMTArgs(
		tmtConfig{Plan: "/plans/smoke"},
		"/work/tmt",
		tmtRunSettings{
			Provision: ProvisionVirtual, ImagePath: "/path/to/image.qcow2",
			Connection: ConnectionOptions{User: "azureuser"},
			RPMs:       []string{"/rpms/component.rpm", "/rpms/component-tests.rpm"},
		},
		[]string{"memory >= 4 GB", "boot.method = uefi"},
	)

	assert.Equal(t, []string{
		"run", "--all", "--keep", "--id", "/work/tmt", "--workdir-root", "/work/workdir-root",
		"plan", "--name", "^/plans/smoke$",
		"provision", "--how", "virtual", "--become", "--image", "/path/to/image.qcow2", "--user", "azureuser",
		"--hardware", "memory >= 4 GB", "--hardware", "boot.method = uefi",
		"prepare", "--insert", "--how", "install", "--name", tmtCandidateRPMPrepareStepName,
		"--package", "/rpms/component.rpm",
		"--package", "/rpms/component-tests.rpm",
		"report", "--insert", "--how", "junit", "--name", tmtJUnitPhase, "--no-include-output-log",
	}, args)
	assert.NotContains(t, args, "discover")
	assert.NotContains(t, args, "execute")
	assert.NotContains(t, args, "finish")
}

func TestComponentTMTArgsVirtualProvisioner(t *testing.T) {
	args := componentTMTArgs(
		tmtConfig{Plan: "/plans/smoke"},
		"/work/tmt",
		tmtRunSettings{
			Provision: ProvisionVirtual, ImagePath: "/path/to/image.qcow2",
			Connection: ConnectionOptions{User: "tester"},
			RPMs:       []string{"/rpms/component.rpm"},
		},
		[]string{"boot.method = uefi"},
	)

	assert.Equal(t, []string{
		"run", "--all", "--keep", "--id", "/work/tmt", "--workdir-root", "/work/workdir-root",
		"plan", "--name", "^/plans/smoke$",
		"provision", "--how", "virtual", "--become", "--image", "/path/to/image.qcow2", "--user", "tester",
		"--hardware", "boot.method = uefi",
		"prepare", "--insert", "--how", "install", "--name", tmtCandidateRPMPrepareStepName,
		"--package", "/rpms/component.rpm",
		"report", "--insert", "--how", "junit", "--name", tmtJUnitPhase, "--no-include-output-log",
	}, args)
}

func TestComponentTMTArgsLocalProvisioner(t *testing.T) {
	// Pass an image path and hardware constraints the local provisioner cannot
	// use, so the assertions below prove they are suppressed rather than merely
	// absent from the input.
	args := componentTMTArgs(
		tmtConfig{Plan: "/plans/smoke"},
		"/work/tmt",
		tmtRunSettings{
			Provision: tmtProvisionLocal, ImagePath: "/path/to/image.qcow2",
			RPMs: []string{"/rpms/component.rpm"},
		},
		[]string{"memory >= 4 GB", "boot.method = uefi"},
	)

	assert.Equal(t, []string{
		"run", "--all", "--keep", "--id", "/work/tmt", "--workdir-root", "/work/workdir-root",
		"plan", "--name", "^/plans/smoke$",
		"provision", "--how", "local", "--become",
		"prepare", "--insert", "--how", "install", "--name", tmtCandidateRPMPrepareStepName,
		"--package", "/rpms/component.rpm",
		"report", "--insert", "--how", "junit", "--name", tmtJUnitPhase, "--no-include-output-log",
	}, args)
	assert.NotContains(t, args, "--image")
	assert.NotContains(t, args, "--hardware")
}

func TestComponentTMTArgsOmitsNameWhenPlanIsEmpty(t *testing.T) {
	args := componentTMTArgs(
		tmtConfig{},
		"/work/tmt",
		tmtRunSettings{Provision: tmtProvisionLocal, RPMs: []string{"/rpms/component.rpm"}},
		nil,
	)

	assert.Equal(t, []string{
		"run", "--all", "--keep", "--id", "/work/tmt", "--workdir-root", "/work/workdir-root",
		"plan",
		"provision", "--how", "local", "--become",
		"prepare", "--insert", "--how", "install", "--name", tmtCandidateRPMPrepareStepName,
		"--package", "/rpms/component.rpm",
		"report", "--insert", "--how", "junit", "--name", tmtJUnitPhase, "--no-include-output-log",
	}, args)
}

func TestExactPlanNamePattern(t *testing.T) {
	for _, testCase := range []struct {
		plan    string
		pattern string
		matches []string
		rejects []string
	}{
		{
			// A plan whose name is a prefix of a sibling plan, as in Fedora's
			// selinux-policy dist-git ('/plans/tests' and '/plans/tests-10m').
			plan:    "/plans/tests",
			pattern: "^/plans/tests$",
			matches: []string{"/plans/tests"},
			rejects: []string{"/plans/tests-10m", "/plans/tests/extra", "/old/plans/tests"},
		},
		{
			plan:    "/plans/c++.v1",
			pattern: `^/plans/c\+\+\.v1$`,
			matches: []string{"/plans/c++.v1"},
			rejects: []string{"/plans/cv1", "/plans/c++xv1"},
		},
	} {
		t.Run(testCase.plan, func(t *testing.T) {
			pattern := exactPlanNamePattern(testCase.plan)
			assert.Equal(t, testCase.pattern, pattern)

			compiled := regexp.MustCompile(pattern)

			for _, name := range testCase.matches {
				assert.True(t, compiled.MatchString(name), "pattern %q must match %q", pattern, name)
			}

			for _, name := range testCase.rejects {
				assert.False(t, compiled.MatchString(name), "pattern %q must not match %q", pattern, name)
			}
		})
	}
}

func TestComponentTMTArgsAnchorsPlanName(t *testing.T) {
	args := componentTMTArgs(
		tmtConfig{Plan: "/plans/tests"},
		"/work/tmt",
		tmtRunSettings{Provision: tmtProvisionLocal, RPMs: []string{"/rpms/component.rpm"}},
		nil,
	)

	nameIndex := slices.Index(args, "--name")
	require.GreaterOrEqual(t, nameIndex, 0)
	require.Less(t, nameIndex+1, len(args))
	assert.Equal(t, "^/plans/tests$", args[nameIndex+1])
	assert.NotContains(t, args, "/plans/tests")
}

func TestExportedPlanProvisionRequestsOnlyTheNamedPlan(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)

	var exportArgs []string

	testEnv.CmdFactory.RunAndGetOutputHandler = func(command *exec.Cmd) (string, error) {
		exportArgs = command.Args[1:]

		// Even when tmt returns a sibling plan, only the exact name is used.
		return `[
			{"name": "/plans/tests-10m", "provision": [{"hardware": {"memory": ">= 8 GB"}}]},
			{"name": "/plans/tests", "provision": [{"hardware": {"memory": ">= 4 GB"}}]}
		]`, nil
	}

	provision, err := exportedPlanProvision(testEnv.Env, "/work/repo", "/work/tmt/venv/bin/tmt", "/plans/tests", "")

	require.NoError(t, err)
	assert.Equal(t, []string{"plan", "export", "^/plans/tests$", "--how", "json"}, exportArgs)
	assert.Equal(t, map[string]any{"memory": ">= 4 GB"}, provision["hardware"])
}

func TestVirtualGuestUser(t *testing.T) {
	for _, test := range []struct {
		name     string
		plan     string
		override string
		want     string
	}{
		{name: "missing user", plan: `[{"name":"/plans/smoke","provision":[{}]}]`, want: "azureuser"},
		{name: "root default", plan: `[{"name":"/plans/smoke","provision":[{"user":"root"}]}]`, want: "azureuser"},
		{name: "plan user", plan: `[{"name":"/plans/smoke","provision":[{"user":"tester"}]}]`, want: "tester"},
		{
			name: "explicit override", plan: `[{"name":"/plans/smoke","provision":[{"user":"tester"}]}]`,
			override: "custom", want: "custom",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			testEnv := testutils.NewTestEnv(t)
			require.NoError(t, fileutils.WriteFile(
				testEnv.TestFS, "/source/.fmf/version", []byte("1\n"), fileperms.PrivateFile,
			))
			testEnv.CmdFactory.RunAndGetOutputHandler = func(*exec.Cmd) (string, error) {
				return test.plan, nil
			}
			mapping := projectconfig.ResolvedTest{
				Name: "smoke", Definition: projectconfig.TestDefinition{
					Type: "tmt", Tmt: map[string]any{"plan": "/plans/smoke"},
				},
			}

			err := runOneTMTTest(testEnv.Env, mapping, tmtRunSettings{
				WorkDir: "/project/work", TMTProgramPath: "/venv/bin/tmt",
				Provision: ProvisionVirtual, SourceDir: "/source",
				Connection: ConnectionOptions{User: test.override},
			}, &azldev.TestRunResult{})

			require.NoError(t, err)

			command := testEnv.CommandsExecuted[len(testEnv.CommandsExecuted)-1]
			userIndex := slices.Index(command, "--user")
			require.GreaterOrEqual(t, userIndex, 0)
			assert.Equal(t, test.want, command[userIndex+1])
			assert.Contains(t, command, "--become")
		})
	}
}

func TestOverrideTMTPlanCopiesRatherThanMutatesSharedMap(t *testing.T) {
	sharedTmt := map[string]any{"plan": "/plans/ci"}
	tests := []projectconfig.ResolvedTest{
		{Name: "a", Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: sharedTmt}},
		{Name: "b", Definition: projectconfig.TestDefinition{Type: "tmt", Tmt: sharedTmt}},
	}

	result := overrideTMTPlan(tests, "/plans/all")

	assert.Equal(t, "/plans/all", result[0].Definition.Tmt["plan"])
	assert.Equal(t, "/plans/all", result[1].Definition.Tmt["plan"])
	assert.Equal(t, "/plans/ci", sharedTmt["plan"], "original map must not be mutated")
}

func TestTMTCommandEnv(t *testing.T) {
	testCases := map[string]struct {
		pluginDir      string
		provision      string
		bootTimeoutSet string
		pluginsSet     string
		expected       []string
	}{
		"local provisioner acknowledges host modification": {
			provision: tmtProvisionLocal,
			expected:  []string{"TMT_BOOT_TIMEOUT=300", "TMT_FEELING_SAFE=1"},
		},
		"virtual provisioner omits the acknowledgement": {
			pluginDir: "/work/test/tmt-plugins",
			provision: ProvisionVirtual,
			expected:  []string{"TMT_PLUGINS=/work/test/tmt-plugins", "TMT_BOOT_TIMEOUT=300"},
		},
		"explicit boot timeout is preserved": {
			provision:      tmtProvisionLocal,
			bootTimeoutSet: "900",
			expected:       []string{"TMT_FEELING_SAFE=1"},
		},
		"virtual provisioner keeps a caller plugin directory": {
			pluginDir:  "/work/test/tmt-plugins",
			provision:  ProvisionVirtual,
			pluginsSet: "/caller/plugins",
			expected:   []string{"TMT_PLUGINS=/work/test/tmt-plugins:/caller/plugins", "TMT_BOOT_TIMEOUT=300"},
		},
		"virtual provisioner keeps several caller plugin directories": {
			pluginDir:  "/work/test/tmt-plugins",
			provision:  ProvisionVirtual,
			pluginsSet: "/caller/one:/caller/two",
			expected:   []string{"TMT_PLUGINS=/work/test/tmt-plugins:/caller/one:/caller/two", "TMT_BOOT_TIMEOUT=300"},
		},
		"caller plugins are inherited unchanged without a generated directory": {
			provision:  tmtProvisionLocal,
			pluginsSet: "/caller/plugins",
			expected:   []string{"TMT_BOOT_TIMEOUT=300", "TMT_FEELING_SAFE=1"},
		},
	}

	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			testEnv := testutils.NewTestEnv(t)
			osEnv, ok := testEnv.TestOSEnv.(*testctx.TestOSEnv)
			require.True(t, ok)

			if testCase.bootTimeoutSet != "" {
				osEnv.SetEnv("TMT_BOOT_TIMEOUT", testCase.bootTimeoutSet)
			}

			if testCase.pluginsSet != "" {
				osEnv.SetEnv("TMT_PLUGINS", testCase.pluginsSet)
			}

			vars := tmtCommandEnv(testEnv.Env, testCase.pluginDir, testCase.provision, "")

			assert.Equal(t, testCase.expected, vars)
		})
	}
}

func TestTMTCommandEnvRemoteRunRoot(t *testing.T) {
	const runRoot = "/var/tmp/azldev-tmt-123456"

	testEnv := testutils.NewTestEnv(t)

	connectVars := tmtCommandEnv(testEnv.Env, "/plugins", ProvisionConnect, runRoot)
	assert.Contains(t, connectVars, "TMPDIR="+filepath.Join(runRoot, tmtRunTempDir))
	assert.Contains(t, connectVars, "AZLDEV_TMT_CONNECT_RUN_ROOT="+runRoot)

	virtualVars := tmtCommandEnv(testEnv.Env, "/plugins", ProvisionVirtual, runRoot)
	assert.Contains(t, virtualVars, "TMPDIR="+filepath.Join(runRoot, tmtRunTempDir))
	assert.Contains(t, virtualVars, "AZLDEV_TMT_CONNECT_RUN_ROOT=")
}

func TestPrepareTMTTestDirSSHPlugins(t *testing.T) {
	for _, provision := range []string{ProvisionVirtual, ProvisionConnect, tmtProvisionLocal} {
		t.Run(provision, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			dir, err := prepareTMTTestDir(env.Env, "/project/test", tmtRunSettings{Provision: provision})
			require.NoError(t, err)

			if provision == tmtProvisionLocal {
				assert.Empty(t, dir)

				return
			}

			plugin, err := fileutils.ReadFile(env.TestFS, filepath.Join(dir, "azldev_ssh.py"))
			require.NoError(t, err)
			assert.Contains(t, string(plugin), "GuestSsh.pull = _azldev_pull")
			assert.Contains(t, string(plugin), "GuestSsh.stop = _azldev_stop")
			assert.Contains(t, string(plugin),
				`shlex.join(["sudo", "-n", "sh", "-c", cleanup, "sh", _azldev_connect_run_root])`)
			assert.Contains(t, string(plugin),
				`if test -e "$1/.azldev-tmt-host" || test -L "$1/.azldev-tmt-host"; then exit 0; fi\n'`+
					"\n\t\t\t"+`'rm -rf --one-file-system -- "$1"'`)
			assert.Contains(t, string(plugin), "/var/tmp/azldev-tmt-[0-9]+")
			assert.Contains(t, string(plugin), "cleanup_error")
			assert.NotContains(t, string(plugin), "testcloud")

			_, err = env.TestFS.Stat(filepath.Join(dir, "azldev_testcloud.py"))
			if provision == ProvisionConnect {
				require.ErrorIs(t, err, fs.ErrNotExist)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestWriteTestcloudPlugin(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	pluginDir, err := prepareTMTTestDir(testEnv.Env, "/project/test", tmtRunSettings{Provision: ProvisionVirtual})

	require.NoError(t, err)
	plugin, err := fileutils.ReadFile(testEnv.TestFS, filepath.Join(pluginDir, "azldev_testcloud.py"))
	require.NoError(t, err)

	pluginText := string(plugin)

	assert.Contains(t, pluginText, "\nimport tmt.steps.provision.testcloud as testcloud\n")
	assert.NotContains(t, pluginText, "GuestSsh.pull")
	assert.Contains(t, pluginText,
		"testcloud.GuestTestcloud.prepare_ssh_key = _azldev_prepare_ssh_key")
	assert.Contains(t, pluginText, "if self._domain.coreos:\n\t\treturn public_key")
	assert.Contains(t, pluginText, `rules = ["firewall-cmd --add-service=ssh"]`)
	sessionSetup := regexp.MustCompile(`(?s)if self\.connection == "session":\n(.*?)\n\tself\._instance`).
		FindStringSubmatch(pluginText)
	require.Len(t, sessionSetup, 2)
	assert.Contains(t, sessionSetup[1], "_azldev_bind_readiness_to_loopback(self._domain.network_configuration)")

	assert.Regexp(t, `"firewall-cmd --permanent --add-port=10022/tcp",\s+"firewall-cmd --add-port=10022/tcp"`,
		sessionSetup[1], "the readiness rule must be saved before opening the runtime port")
	assert.Equal(t, 1, strings.Count(pluginText, "--permanent"), "only the readiness rule should persist")
	assert.Contains(t, pluginText, `hostfwd=tcp:127.0.0.1:\2-:10022`)
	assert.Contains(t, pluginText, `raise ProvisionError("Cannot bind the testcloud readiness forward to host loopback.")`)
	assert.Contains(t, pluginText, "self._instance.workarounds.add(")
	assert.Contains(t, pluginText, "command -v firewall-cmd")
	assert.Contains(t, pluginText, "firewall_state=$(firewall-cmd --state 2>&1)")
	assert.Contains(t, pluginText, `if [ "$status" -eq 252 ]; then`)
	assert.Contains(t, pluginText, `exit "$status"`)
	assert.Contains(t, pluginText, "failed to configure guest firewalld")
	assert.NotContains(t, pluginText, "firewall-cmd --add-service=ssh || :")
}

func TestTestcloudFirewallCloudInitRoundTrip(t *testing.T) {
	// testcloud 0.13.0 emits Python repr() lists as YAML. Its single-quoted
	// scalars preserve backslash escapes rather than decoding them.
	setup := regexp.MustCompile(`(?s)firewall_setup = \(\n(.*?)\n\t\)`).
		FindStringSubmatch(testcloudPluginTemplate)
	require.Len(t, setup, 2, "firewall setup must use single-line shell fragments")

	var script strings.Builder

	for _, line := range strings.Split(setup[1], "\n") {
		fragment := strings.TrimSpace(line)
		require.True(t, strings.HasPrefix(fragment, "'") && strings.HasSuffix(fragment, "'"))
		script.WriteString(fragment[1 : len(fragment)-1])
	}

	shell := script.String() + "firewall-cmd --add-service=ssh && firewall-cmd --permanent --add-port=10022/tcp && " +
		"firewall-cmd --add-port=10022/tcp"
	require.NotContains(t, shell, "'")
	require.NotContains(t, shell, "\\")
	require.NotContains(t, shell, "\n")

	var commands [][]string

	err := yaml.Unmarshal([]byte("- ['sh', '-c', '"+shell+"']\n"), &commands)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"sh", "-c", shell}}, commands)
}
