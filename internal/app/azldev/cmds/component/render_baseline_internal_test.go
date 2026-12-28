// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components/components_testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/git"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestSnapshotRenderBaselineUsesPrivateCommittedIndex(t *testing.T) {
	env := testutils.NewTestEnv(t)

	const (
		baseline = "/staging/committed-output"
		index    = "/staging/committed-output.index"
		specPath = "c/curl/curl.spec"
	)

	require.NoError(t, fileutils.WriteFile(env.TestFS, "/project/specs/"+specPath,
		[]byte("uncommitted"), fileperms.PublicFile))
	env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
		switch {
		case slices.Contains(cmd.Args, "--show-toplevel"):
			return renderTestProjectRoot, nil
		case slices.Contains(cmd.Args, "HEAD^{commit}"):
			return "committed-head", nil
		case slices.Contains(cmd.Args, "committed-head^{tree}"):
			return "project-tree", nil
		case slices.Contains(cmd.Args, "--full-tree"):
			return "040000 tree rendered-tree\tspecs\x00", nil
		default:
			assert.Equal(t, []string{
				"git", "-C", renderTestProjectRoot, "--literal-pathspecs",
				"ls-tree", "-r", "-z", "--name-only", "rendered-tree", "--", "c/curl",
			}, cmd.Args)

			return specPath + "\x00", nil
		}
	}

	repo, err := git.OpenRepo(env.Env, env.Env, renderTestProjectRoot)
	require.NoError(t, err)

	original := openRenderRepo
	openRenderRepo = func(*azldev.Env) (*git.Repo, string, error) { return repo, renderTestProjectRoot, nil }

	t.Cleanup(func() { openRenderRepo = original })

	var commands []string

	env.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
		assert.Contains(t, cmd.Env, "GIT_INDEX_FILE="+index)
		assert.Equal(t, []string{"git", "-C", renderTestProjectRoot, "-c", "core.sparseCheckout=false"}, cmd.Args[:5])
		commands = append(commands, cmd.Args[5])

		if cmd.Args[5] == "read-tree" {
			assert.Equal(t, "rendered-tree", cmd.Args[6])

			return nil
		}

		assert.Equal(t, []string{
			"checkout-index", "-z", "--stdin", "--prefix=" + baseline + "/",
		}, cmd.Args[5:])
		input, readErr := io.ReadAll(cmd.Stdin)
		require.NoError(t, readErr)
		assert.Equal(t, specPath+"\x00", string(input))

		return fileutils.WriteFile(env.TestFS, filepath.Join(baseline, specPath),
			[]byte("committed"), fileperms.PublicFile)
	}

	got, err := snapshotRenderBaseline(env.Env, "/staging", "/project/specs", []string{"curl"})
	require.NoError(t, err)
	assert.Equal(t, baseline, got)
	assert.Equal(t, []string{"read-tree", "checkout-index"}, commands)

	content, err := fileutils.ReadFile(env.TestFS, filepath.Join(got, specPath))
	require.NoError(t, err)
	assert.Equal(t, "committed", string(content))
	content, err = fileutils.ReadFile(env.TestFS, "/project/specs/"+specPath)
	require.NoError(t, err)
	assert.Equal(t, "uncommitted", string(content))

	orphans, err := findOrphanRenderedDirs(env.TestFS, got, []string{"curl"})
	require.NoError(t, err)
	assert.Empty(t, orphans)
}

func TestRenderComparisonUsesLockModeBaseline(t *testing.T) {
	const onlyWorkingDiffers = "only working output differs"

	for _, lockless := range []bool{false, true} {
		for _, dirty := range []string{"identical to candidate", "invalid spec", changeTypeDeleted, onlyWorkingDiffers} {
			t.Run(fmt.Sprintf("lockless=%t/%s", lockless, dirty), func(t *testing.T) {
				env := testutils.NewTestEnv(t)
				comp := components_testutils.NewMockComponent(gomock.NewController(t))
				comp.EXPECT().GetName().AnyTimes().Return("curl")
				comp.EXPECT().GetConfig().AnyTimes().Return(&projectconfig.ComponentConfig{
					Render: projectconfig.ComponentRenderConfig{SkipFileFilter: true},
				})

				candidate := renderTestSpec("0.9.13", "6", "")
				require.NoError(t, fileutils.WriteFile(env.TestFS, "/staging/curl/curl.spec",
					[]byte(candidate), fileperms.PublicFile))

				committed := renderTestSpec("0.9.12", "5", "")
				if dirty == onlyWorkingDiffers {
					committed = candidate
				}

				require.NoError(t, fileutils.WriteFile(env.TestFS, "/committed/curl/curl.spec",
					[]byte(committed), fileperms.PublicFile))

				if dirty != changeTypeDeleted {
					content := candidate
					if dirty == "invalid spec" || dirty == onlyWorkingDiffers {
						content = "%if broken"
					}

					require.NoError(t, fileutils.WriteFile(env.TestFS, "/output/curl/curl.spec",
						[]byte(content), fileperms.PublicFile))
				}

				prep := &preparedComponent{
					comp: comp, specFilename: "curl.spec", compOutputDir: "/output/curl",
					baselineDir: "/committed/curl", lockless: lockless,
				}
				if lockless {
					prep.update = &locklessRenderUpdate{local: true}
				}

				env.CmdFactory.RegisterCommandInSearchPath("rpmspec")
				env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
					assert.Equal(t, "rpmspec", cmd.Args[0])
					assert.NotEqual(t, prep.compOutputDir, cmd.Dir)
					content, err := fileutils.ReadFile(env.TestFS, cmd.Args[len(cmd.Args)-1])
					require.NoError(t, err)

					version, release := "0.9.12", "5"
					if strings.Contains(string(content), "0.9.13") {
						version, release = "0.9.13", "6"
					}

					return "name=curl\nepoch=0\nversion=" + version + "\nrelease=" + release + "\n", nil
				}

				stubRenderAutoreleaseDetection(t, env)

				mockResults := map[string]*sources.ComponentMockResult{"curl": {}}

				for _, checkOnly := range []bool{true, false} {
					if lockless && dirty == onlyWorkingDiffers && !checkOnly {
						continue
					}

					changed, err := finishComponentRender(env.Env, prep, mockResults, "/staging", true, checkOnly, false)
					require.NoError(t, err)

					wantChanged := dirty != "identical to candidate"
					if lockless {
						wantChanged = dirty != onlyWorkingDiffers
					}

					assert.Equal(t, wantChanged, changed)
				}
			})
		}
	}
}

func TestLockedRenderSkipsCommittedBaseline(t *testing.T) {
	env := testutils.NewTestEnv(t)
	env.AddUpstreamComponent(t, "curl")
	env.Config.LocklessComponents = map[string]bool{"orphan": true}

	originalOpen := openRenderRepo
	openRenderRepo = func(*azldev.Env) (*git.Repo, string, error) {
		t.Fatal("locked rendering must not snapshot committed output")

		return nil, "", errors.New("unexpected baseline query")
	}

	prepared := false
	originalPreparer := constructSourcePreparer
	constructSourcePreparer = func(
		_ sourceproviders.SourceManager, _ opctx.FS, _ opctx.EventListener, _ opctx.DryRunnable,
		_ ...sources.PreparerOption,
	) (sources.SourcePreparer, error) {
		return &renderModeObservingPreparer{
			observe: func(components.Component) { prepared = true },
			err:     errors.New("stop after observing source preparation"),
		}, nil
	}

	t.Cleanup(func() {
		openRenderRepo = originalOpen
		constructSourcePreparer = originalPreparer
	})

	_, err := RenderComponents(env.Env, &RenderOptions{
		ComponentFilter: components.ComponentFilter{IncludeAllComponents: true, SkipLockValidation: true},
		OutputDir:       "/rendered", OutputDirExplicit: true, CleanStale: true, Force: true,
	})
	require.NoError(t, err)
	assert.True(t, prepared)
}

func TestRenderOrphanCleanupByLockMode(t *testing.T) {
	for _, lockless := range []bool{false, true} {
		for _, state := range []string{"uncommitted", "committed", changeTypeDeleted} {
			t.Run(fmt.Sprintf("lockless=%t/%s", lockless, state), func(t *testing.T) {
				env := testutils.NewTestEnv(t)
				env.Config.LocklessComponents = map[string]bool{"orphan": lockless}
				require.NoError(t, fileutils.MkdirAll(env.TestFS, "/committed"))

				if state != changeTypeDeleted {
					require.NoError(t, fileutils.MkdirAll(env.TestFS, "/output/o/orphan"))
				}

				if state != "uncommitted" {
					require.NoError(t, fileutils.MkdirAll(env.TestFS, "/committed/o/orphan"))
				}

				options := &RenderOptions{
					ComponentFilter: components.ComponentFilter{IncludeAllComponents: true},
					OutputDir:       "/output", CleanStale: true,
				}
				err := checkOnlyRenderResult(env.Env, options, nil, nil)

				wantOrphan := state != changeTypeDeleted
				if lockless {
					wantOrphan = false
				}

				if wantOrphan {
					require.ErrorContains(t, err, "o/orphan")
				} else {
					require.NoError(t, err)
				}

				require.NoError(t, pruneOrphanRenderedDirs(env.Env, "/output", nil))
				exists, err := fileutils.DirExists(env.TestFS, "/output/o/orphan")
				require.NoError(t, err)
				assert.Equal(t, state != changeTypeDeleted && !wantOrphan, exists)
			})
		}
	}
}

func TestRenderOrphanCleanupPreservesLocklessDirectoriesAndAliases(t *testing.T) {
	env := testutils.NewTestEnv(t)

	env.Config.LocklessComponents = map[string]bool{"libxml++": true}
	for _, path := range []string{"l/libxml++", "l/libxml%2B%2B", "l/locked-orphan", "c/curl"} {
		require.NoError(t, fileutils.WriteFile(env.FS(), "/output/"+path+"/keep",
			[]byte(path), fileperms.PublicFile))
	}

	orphans, err := findRenderOrphanDirs(env.Env, "/output", []string{"curl"})
	require.NoError(t, err)
	assert.Equal(t, []string{"l/locked-orphan"}, orphans)
	require.NoError(t, pruneOrphanRenderedDirs(env.Env, "/output", []string{"curl"}))

	for _, path := range []string{"l/libxml++", "l/libxml%2B%2B", "c/curl"} {
		content, err := fileutils.ReadFile(env.FS(), "/output/"+path+"/keep")
		require.NoError(t, err)
		assert.Equal(t, path, string(content))
	}
}

func TestRenderLocklessOnlyIgnoresCleanStale(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		all, custom bool
	}{
		{name: "single component"},
		{name: "custom output without force", all: true, custom: true},
		{name: "all lockless components", all: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.AddUpstreamComponent(t, "curl")
			env.Config.LocklessComponents = map[string]bool{"curl": true}
			env.Config.Project.RenderedSpecsDir = "/project/rendered"
			require.NoError(t, fileutils.WriteFile(env.FS(), "/project/rendered/o/old/keep",
				[]byte("preserve output"), fileperms.PublicFile))
			_, repo, _ := testNativeRepoWithCommits(t, []testRepoCommit{{files: map[string][]byte{
				"README": []byte("project"),
			}}})
			originalOpen, originalPreparer := openRenderRepo, constructSourcePreparer
			openRenderRepo = func(*azldev.Env) (*git.Repo, string, error) {
				return repo, renderTestProjectRoot, nil
			}
			prepared := false
			constructSourcePreparer = func(
				_ sourceproviders.SourceManager, _ opctx.FS, _ opctx.EventListener, _ opctx.DryRunnable,
				_ ...sources.PreparerOption,
			) (sources.SourcePreparer, error) {
				return &renderModeObservingPreparer{
					observe: func(components.Component) { prepared = true },
					err:     errors.New("stop after observing source preparation"),
				}, nil
			}

			t.Cleanup(func() {
				openRenderRepo = originalOpen
				constructSourcePreparer = originalPreparer
			})

			filter := components.ComponentFilter{
				IncludeAllComponents: testCase.all, SkipLockValidation: true,
			}
			if !testCase.all {
				filter.ComponentNamePatterns = []string{"curl"}
			}

			_, err := RenderComponents(env.Env, &RenderOptions{
				ComponentFilter: filter, OutputDir: "/project/rendered",
				OutputDirExplicit: testCase.custom, CleanStale: true,
			})
			require.NoError(t, err)
			assert.True(t, prepared)

			content, err := fileutils.ReadFile(env.FS(), "/project/rendered/o/old/keep")
			require.NoError(t, err)
			assert.Equal(t, "preserve output", string(content))
		})
	}
}
