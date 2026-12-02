// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"errors"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components/components_testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const renderTestAuthorIdentity = "Test Author <author@example.com> 1796169600 +0000"

func TestFinishLocklessRender_AutoreleaseChangelog(t *testing.T) {
	const oldEntry = "* Mon Nov 30 2026 Previous Author <old@example.com> - 1-8\n- Preserve spaces  \n"

	for _, testCase := range []struct {
		name      string
		existing  bool
		carried   bool
		replaced  bool
		checkOnly bool
		wantEntry bool
	}{
		{name: "initial render", wantEntry: true},
		{name: "migration from processed spec", existing: true, wantEntry: true},
		{name: "unchanged changelog file", existing: true, carried: true},
		{name: "changed changelog file", existing: true, carried: true, replaced: true, wantEntry: true},
		{name: "check-only migration", existing: true, checkOnly: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			content := renderTestSpec("1", "%autorelease -b 9", "%autochangelog\n")
			require.NoError(t, fileutils.WriteFile(env.FS(), testRenderStagingDir+"/curl.spec",
				[]byte(content), fileperms.PublicFile))
			require.NoError(t, fileutils.WriteFile(env.FS(), testRenderStagingDir+"/changelog",
				[]byte(oldEntry), fileperms.PublicFile))

			update := &locklessRenderUpdate{
				repoRoot: "/project", path: "SPECS/c/curl", name: "curl",
				message: "Migrate curl", changes: "abc123 Upstream fix",
			}

			if testCase.existing {
				oldSpec := "## RPMAUTOSPEC: autorelease, autochangelog\n" + renderTestSpec("1", "8", oldEntry)
				if testCase.carried {
					oldSpec = content + "# Previous render\n"
				}

				files := map[string][]byte{"curl.spec": []byte(oldSpec)}
				if testCase.carried {
					files["changelog"] = []byte(oldEntry)
					if testCase.replaced {
						files["changelog"] = []byte("different committed changelog\n")
					}
				}

				_, repo, hashes := testNativeRepoWithCommits(t, []testRepoCommit{{files: files}})
				tree, err := repo.Tree(t.Context(), hashes[0])
				require.NoError(t, err)

				update.history.tree = tree
				update.lastCommit = hashes[0]

				require.NoError(t, fileutils.WriteFile(env.FS(), testRenderOutputDir+"/curl.spec",
					[]byte(oldSpec), fileperms.PublicFile))
			}

			history := &fakeRenderNEVRHistory{
				committed: testSpecInfo(t, "1-8"), rendered: testSpecInfo(t, "1-9"),
			}
			opened := stubRenderNEVRHistory(t, history)

			env.CmdFactory.RegisterCommandInSearchPath("rpmspec")
			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				if cmd.Args[0] == "rpmspec" {
					return "name=curl\nepoch=0\nversion=1\nrelease=8\n", nil
				}

				assert.Equal(t, []string{"git", "-C", "/project", "var", "GIT_AUTHOR_IDENT"}, cmd.Args)

				return renderTestAuthorIdentity, nil
			}
			comp := components_testutils.NewMockComponent(gomock.NewController(t))
			comp.EXPECT().GetName().AnyTimes().Return("curl")
			prep := &preparedComponent{
				comp: comp, specFilename: "curl.spec", compOutputDir: testRenderOutputDir,
				lockless: true, update: update,
				baselineDir: testRenderOutputDir,
			}

			stubRenderAutoreleaseDetection(t, env)
			changed, err := finishComponentRender(env.Env, prep,
				map[string]*sources.ComponentMockResult{"curl": {}}, "/staging", true, testCase.checkOnly, false)
			require.NoError(t, err)
			assert.True(t, changed)

			dir := testRenderOutputDir
			if testCase.checkOnly {
				dir = testRenderStagingDir

				assert.Zero(t, *opened)
			} else {
				assert.True(t, history.removed)
			}

			changelog, err := fileutils.ReadFile(env.FS(), filepath.Join(dir, "changelog"))
			require.NoError(t, err)

			if testCase.wantEntry {
				assert.Equal(t, "* Wed Dec 02 2026 Test Author <author@example.com> - 1-9\n"+
					"- Migrate curl\n- abc123 Upstream fix\n\n"+oldEntry, string(changelog))
			} else {
				assert.Equal(t, oldEntry, string(changelog))
			}

			specContent, err := fileutils.ReadFile(env.FS(), filepath.Join(dir, "curl.spec"))
			require.NoError(t, err)
			assert.Equal(t, content, string(specContent), "keep autorelease and autochangelog unprocessed")
		})
	}
}

func TestFinishAutoreleaseChangelog_MessageDetection(t *testing.T) {
	for _, testCase := range []struct {
		name, explicit, want string
		dirty, initial       bool
	}{
		{name: "initial render", initial: true, want: renderInitialMessage},
		{name: "detected message", want: "Enable feature b\n- Enable feature c"},
		{name: "uncommitted inputs", dirty: true},
		{name: "explicit message", dirty: true, explicit: "Explicit migration", want: "Explicit migration"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			working := map[string][]byte{}
			if testCase.dirty {
				working["azldev.toml"] = detectorTestConfig("dirty")
			}

			detector, hashes := newDetectorTest(t, detectorTestCommits(),
				working)
			env := testutils.NewTestEnv(t)

			const path = testRenderStagingDir + "/curl.spec"
			require.NoError(t, fileutils.WriteFile(env.FS(), path,
				[]byte(renderTestSpec("1", "%autorelease", "%autochangelog\n")), fileperms.PublicFile))
			require.NoError(t, fileutils.WriteFile(env.FS(), testRenderStagingDir+"/changelog",
				[]byte("historical changelog\n"), fileperms.PublicFile))

			update := &locklessRenderUpdate{
				repoRoot: "/project", path: "SPECS/c/curl", name: "curl",
				lastCommit: hashes[0], detector: detector, message: testCase.explicit,
			}
			if testCase.initial {
				update.lastCommit = ""
			}

			history := &fakeRenderNEVRHistory{rendered: testSpecInfo(t, "2:1-9")}
			opened := stubRenderNEVRHistory(t, history)
			env.CmdFactory.RunAndGetOutputHandler = func(_ *exec.Cmd) (string, error) {
				return renderTestAuthorIdentity, nil
			}
			stubRenderAutoreleaseDetection(t, env)
			changed, err := finishLocklessSpec(env.Env, path, update, true, false)
			content, readErr := fileutils.ReadFile(env.FS(), testRenderStagingDir+"/changelog")
			require.NoError(t, readErr)

			if testCase.want != "" {
				require.NoError(t, err)
				assert.True(t, changed)
				assert.Equal(t, []string{"dist %{nil}"}, history.renderedDefines)
				assert.Contains(t, string(content), " - 2:1-9\n- "+testCase.want+"\n")
			} else {
				require.ErrorIs(t, err, errUncommittedComponentChanges)
				assert.False(t, changed)
				assert.Zero(t, *opened)
				assert.Equal(t, "historical changelog\n", string(content))
			}
		})
	}
}

func TestRenderAutoreleaseEntry_Errors(t *testing.T) {
	for _, identity := range []string{"invalid", "Author <a@b> bad", "Author <a@b> bad +0000", "Author <a@b> 0 bad"} {
		t.Run(identity, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.CmdFactory.RunAndGetOutputHandler = func(_ *exec.Cmd) (string, error) {
				return identity, nil
			}
			_, err := renderAutoreleaseEntry(env.Env, testSpecInfo(t, "1-9"), &locklessRenderUpdate{})
			require.Error(t, err)
		})
	}

	env := testutils.NewTestEnv(t)
	sentinel := errors.New("identity failed")
	env.CmdFactory.RunAndGetOutputHandler = func(_ *exec.Cmd) (string, error) {
		return "", sentinel
	}
	_, err := renderAutoreleaseEntry(env.Env, testSpecInfo(t, "1-9"), &locklessRenderUpdate{})
	require.ErrorIs(t, err, sentinel)
}
