// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const renderHistoryLogFormat = "--format=%T %an <%ae> %ad %cn <%ce> %cd %s"

func TestRenderHistoryRepo_RenderedDist(t *testing.T) {
	const (
		queryBinary = "rpmspec"
		distRelease = "9.fc43"
	)

	for _, testCase := range []struct {
		name, release string
		defines       []string
	}{
		{name: "build NEVR retains dist", release: distRelease},
		{name: "changelog excludes dist", defines: []string{"dist %{nil}"}, release: "9"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.CmdFactory.RegisterCommandInSearchPath("rpmautospec")
			env.CmdFactory.RegisterCommandInSearchPath(queryBinary)
			history := &renderHistoryRepo{env: env.Env, dir: "/history"}
			queried := false
			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				if cmd.Args[0] != queryBinary {
					return "prepared", nil
				}

				queried = true
				release := distRelease

				if index := slices.Index(cmd.Args, "dist %{nil}"); index >= 0 {
					require.Positive(t, index)
					assert.Equal(t, "--define", cmd.Args[index-1])

					release = "9"
				}

				return "name=curl\nepoch=0\nversion=1\nrelease=" + release + "\n", nil
			}

			info, err := history.Rendered(testRenderStagingDir, "curl.spec", testCase.defines...)
			require.NoError(t, err)
			assert.True(t, queried)
			assert.Equal(t, testCase.release, info.Version.Release())
		})
	}
}

func TestRenderHistoryRepo_ReleaseWithoutBase(t *testing.T) {
	for _, testCase := range []struct{ release, want string }{
		{"%autorelease -b 9 -e test", "%autorelease -e test"},
		{"%autorelease -b 9 -p -e test", "%autorelease -p -e test"},
		{
			"%{?autorelease:%{autorelease -b 9 -p -e test}}%{!?autorelease:1%{?dist}}",
			"%{?autorelease:%{autorelease -p -e test}}%{!?autorelease:1%{?dist}}",
		},
	} {
		t.Run(testCase.release, func(t *testing.T) {
			env := testutils.NewTestEnv(t)

			const filename = "curl.spec"

			content := withDevelSubpackage(renderTestSpec("1", testCase.release, ""),
				"7.static")
			require.NoError(t, fileutils.WriteFile(env.FS(), testRenderStagingDir+"/"+filename,
				[]byte(content), fileperms.PublicFile))
			history := &renderHistoryRepo{env: env.Env, dir: "/history"}
			env.CmdFactory.RegisterCommandInSearchPath("rpmautospec")

			staged, checkedOut, calculated := false, false, false
			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				if cmd.Args[0] == "rpmautospec" {
					assert.Equal(t, []string{"rpmautospec", "calculate-release", "--number-only", filename}, cmd.Args)
					assert.Equal(t, "/history", cmd.Dir)
					assert.True(t, checkedOut, "calculate against the prospective render's checked-out history")

					calculated = true

					return "Calculated release number: 3\n", nil
				}

				require.Equal(t, "git", cmd.Args[0])

				switch cmd.Args[3] {
				case "--work-tree=" + testRenderStagingDir, "update-ref", "clean":
					return "", nil
				case "read-tree":
					if slices.Contains(cmd.Args, "--reset") {
						assert.Equal(t, "prepared-commit", cmd.Args[len(cmd.Args)-1])

						checkedOut = true
					}
				case "write-tree":
					return "prepared-tree", nil
				case "-c":
					assert.Contains(t, cmd.Args, "commit-tree")

					return "prepared-commit", nil
				case "hash-object":
					rewritten, err := fileutils.ReadFile(env.FS(), cmd.Args[len(cmd.Args)-1])
					require.NoError(t, err)
					assert.Contains(t, string(rewritten), "Release: "+testCase.want+"\n")
					assert.Contains(t, string(rewritten), "Release: 7.static\n")
					assert.NotContains(t, string(rewritten), "-b")

					return "unbased-blob", nil
				case "update-index":
					assert.Equal(t, []string{
						"git", "-C", "/history", "update-index",
						"--cacheinfo", "100644", "unbased-blob", filename,
					}, cmd.Args)

					staged = true
				default:
					t.Fatalf("unexpected command: %v", cmd.Args)
				}

				return "", nil
			}

			number, err := history.ReleaseWithoutBase(testRenderStagingDir, filename)
			require.NoError(t, err)
			assert.Equal(t, "Calculated release number: 3\n", number)
			assert.True(t, staged)
			assert.True(t, calculated)

			original, err := fileutils.ReadFile(env.FS(), testRenderStagingDir+"/"+filename)
			require.NoError(t, err)
			assert.Equal(t, content, string(original), "release probing must not modify prepared output")
		})
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Author", "GIT_AUTHOR_EMAIL=author@example.com",
		"GIT_COMMITTER_NAME=Committer", "GIT_COMMITTER_EMAIL=committer@example.com")

	output, err := cmd.CombinedOutput()
	require.NoError(t, err, string(output))

	return strings.TrimSpace(string(output))
}

func writeTestGitFile(t *testing.T, repo, path, content string) {
	t.Helper()

	path = filepath.Join(repo, path)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func commitTestGit(t *testing.T, repo, subject string) {
	t.Helper()

	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-q", "--allow-empty", "-m", subject, "-m", "body for "+subject)
}

func TestRenderHistoryRepoMatchesFilteredHistory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	for _, merge := range []bool{false, true} {
		t.Run(map[bool]string{false: "replay", true: "filter fallback for merges"}[merge], func(t *testing.T) {
			_, filterErr := exec.LookPath("git-filter-repo")
			if merge && filterErr != nil {
				t.Skip("git-filter-repo is not installed")
			}

			root := t.TempDir()
			repo := filepath.Join(root, "project")
			runTestGit(t, root, "init", "-q", "-b", "main", repo)

			writeTestGitFile(t, repo, "specs/c/curl/curl.spec", "v1")
			writeTestGitFile(t, repo, "specs/c/curl-other/curl.spec", "other")
			commitTestGit(t, repo, "add curl")
			writeTestGitFile(t, repo, "base/comps/curl.toml", "config")
			commitTestGit(t, repo, "configure curl")

			if merge {
				runTestGit(t, repo, "checkout", "-q", "-b", "side")
				writeTestGitFile(t, repo, "specs/c/curl/side.patch", "side")
				commitTestGit(t, repo, "side change")
				runTestGit(t, repo, "checkout", "-q", "main")
				writeTestGitFile(t, repo, "README", "readme")
				commitTestGit(t, repo, "main change")
				runTestGit(t, repo, "merge", "-q", "--no-ff", "-m", "merge side", "side")
			}

			writeTestGitFile(t, repo, "specs/c/curl/curl.spec", "v2")
			commitTestGit(t, repo, "update curl")
			runTestGit(t, repo, "rm", "-q", "-r", "specs/c/curl")
			commitTestGit(t, repo, "remove curl")
			writeTestGitFile(t, repo, "specs/c/curl/curl.spec", "v3")
			commitTestGit(t, repo, "restore curl")
			writeTestGitFile(t, repo, "specs/c/curl-other/curl.spec", "other 2")
			commitTestGit(t, repo, "update other")

			testEnv := testutils.NewTestEnv(t)
			dryRun := azldev.NewAppDryRunnable(false)
			cmdFactory, err := azldev.DefaultCmdFactory(dryRun, testEnv.EventListener)
			require.NoError(t, err)

			env := azldev.NewEnv(t.Context(), azldev.EnvOptions{
				ProjectDir: repo, Config: testEnv.Config, DryRunnable: dryRun, EventListener: testEnv.EventListener,
				Interfaces: azldev.SystemInterfaces{
					CmdFactory: cmdFactory, FileSystemFactory: azldev.DefaultFileSystemFactory(),
					OSEnvFactory: azldev.DefaultOSEnvFactory(),
				},
			})

			staging := filepath.Join(root, "staging")
			require.NoError(t, os.Mkdir(staging, 0o755))

			history, err := newRenderHistoryRepo(env, staging, filepath.Join(repo, "specs/c/curl"))
			require.NoError(t, err)

			assert.Equal(t, runTestGit(t, repo, "rev-parse", "HEAD:specs/c/curl"),
				runTestGit(t, history.dir, "rev-parse", "HEAD^{tree}"))

			replayed := runTestGit(t, history.dir, "log", renderHistoryLogFormat)
			if !merge {
				assert.Equal(t, []string{"restore curl", "remove curl", "update curl", "add curl"},
					strings.Split(runTestGit(t, history.dir, "log", "--format=%s"), "\n"))
				assert.Equal(t, "body for add curl",
					runTestGit(t, history.dir, "log", "-1", "--format=%b", "HEAD~3"))
			}

			if filterErr == nil {
				filtered := filepath.Join(root, "filtered")
				runTestGit(t, root, "clone", "-q", "--single-branch", "--no-local", "--", repo, filtered)
				runTestGit(t, filtered, "filter-repo", "--force", "--subdirectory-filter", "specs/c/curl")
				assert.Equal(t, runTestGit(t, filtered, "log", renderHistoryLogFormat), replayed)
			}

			// The project repository is only read; the replay writes its own objects.
			assert.Empty(t, runTestGit(t, repo, "status", "--porcelain"))
			runTestGit(t, repo, "fsck", "--no-progress")

			require.NoError(t, history.Remove())

			entries, err := os.ReadDir(staging)
			require.NoError(t, err)
			assert.Empty(t, entries)
		})
	}
}
