// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"fmt"
	"os/exec"
	"testing"
	"time"

	memfs "github.com/go-git/go-billy/v6/memfs"
	gogit "github.com/go-git/go-git/v6"
	"github.com/go-git/go-git/v6/plumbing/object"
	"github.com/go-git/go-git/v6/storage/memory"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx/opctx_test"
	"github.com/microsoft/azure-linux-dev-tools/internal/lockfile"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/externalcmd"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/git"
	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

const (
	testFingerprintOld = "sha256:old"
	testFingerprintNew = "sha256:new"
	testSpecsDirSPECS  = "/SPECS"
)

// testRepoCommit represents the files added or updated in a single commit.
// Files from previous commits that are not listed here remain unchanged;
// no deletions are modeled.
type testRepoCommit struct {
	files map[string][]byte
}

// testRepoWithCommits creates an in-memory git repo with N sequential commits.
// Returns the repo and a slice of commit hashes (oldest first).
func testRepoWithCommits(
	t *testing.T,
	commits []testRepoCommit,
) (*gogit.Repository, []string) {
	t.Helper()

	repo, err := gogit.Init(memory.NewStorage(), gogit.WithWorkTree(memfs.New()))
	require.NoError(t, err)

	return repo, commitTestRepoFiles(t, repo, commits)
}

// testNativeRepoWithCommits creates an on-disk git repo with N sequential
// commits. Returns the go-git handle (for modifying the worktree), a
// [git.Repo] that reads the repo with the git program, and the commit hashes
// (oldest first). The test is skipped if git is not installed.
func testNativeRepoWithCommits(
	t *testing.T,
	commits []testRepoCommit,
) (*gogit.Repository, *git.Repo, []string) {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	dir := t.TempDir()

	repo, err := gogit.PlainInit(dir, false)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, repo.Close()) })

	hashes := commitTestRepoFiles(t, repo, commits)

	ctrl := gomock.NewController(t)
	cmdFactory, err := externalcmd.NewCmdFactory(
		opctx_test.NewNoOpMockDryRunnable(ctrl),
		opctx_test.NewNoOpMockEventListener(ctrl),
	)
	require.NoError(t, err)

	native, err := git.OpenRepo(t.Context(), cmdFactory, dir)
	require.NoError(t, err)

	return repo, native, hashes
}

// commitTestRepoFiles writes and commits each of commits to repo in order.
// Returns the commit hashes (oldest first).
func commitTestRepoFiles(t *testing.T, repo *gogit.Repository, commits []testRepoCommit) []string {
	t.Helper()

	require.NotEmpty(t, commits, "need at least one commit")

	worktree, err := repo.Worktree()
	require.NoError(t, err)

	baseTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	hashes := make([]string, 0, len(commits))

	for idx, commit := range commits {
		sig := &object.Signature{
			Name:  "Test",
			Email: "test@test.com",
			When:  baseTime.AddDate(0, idx, 0),
		}

		for path, content := range commit.files {
			f, fErr := worktree.Filesystem().Create(path)
			require.NoError(t, fErr)

			_, fErr = f.Write(content)
			require.NoError(t, fErr)
			require.NoError(t, f.Close())

			_, fErr = worktree.Add(path)
			require.NoError(t, fErr)
		}

		hash, commitErr := worktree.Commit(
			fmt.Sprintf("commit %d", idx),
			&gogit.CommitOptions{Author: sig, AllowEmptyCommits: true},
		)
		require.NoError(t, commitErr)

		hashes = append(hashes, hash.String())
	}

	return hashes
}

// testRepoWithTwoCommits is a convenience wrapper around testRepoWithCommits.
func testRepoWithTwoCommits(
	t *testing.T,
	fromFiles, toFiles map[string][]byte,
) (*gogit.Repository, string, string) {
	t.Helper()

	repo, hashes := testRepoWithCommits(t, []testRepoCommit{
		{files: fromFiles},
		{files: toFiles},
	})

	return repo, hashes[0], hashes[1]
}

// marshalLock serializes a lock to TOML bytes for writing into test git repos.
func marshalLock(t *testing.T, lock *lockfile.ComponentLock) []byte {
	t.Helper()

	data, err := toml.Marshal(lock)
	require.NoError(t, err)

	return data
}

// makeLock creates a lock with the given fingerprint and optional upstream commit.
func makeLock(t *testing.T, fingerprint, upstreamCommit string) []byte {
	t.Helper()

	lock := lockfile.New()
	lock.InputFingerprint = fingerprint
	lock.UpstreamCommit = upstreamCommit

	return marshalLock(t, lock)
}

// --- classifyComponent tests ---

func TestClassifyComponent_Changed(t *testing.T) {
	fromLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: testFingerprintOld},
	}
	toLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: testFingerprintNew},
	}

	result := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeChanged, result.ChangeType)
}

func TestClassifyComponent_Unchanged(t *testing.T) {
	locks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:same"},
	}

	result := classifyComponent("curl", locks, locks)
	assert.Equal(t, changeTypeUnchanged, result.ChangeType)
}

func TestClassifyComponent_Added(t *testing.T) {
	fromLocks := map[string]lockfile.ComponentLock{}
	toLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: testFingerprintNew},
	}

	result := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeAdded, result.ChangeType)
}

func TestClassifyComponent_Deleted(t *testing.T) {
	fromLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: testFingerprintOld},
	}
	toLocks := map[string]lockfile.ComponentLock{}

	result := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeDeleted, result.ChangeType)
}

func TestClassifyComponent_NeverExisted(t *testing.T) {
	empty := map[string]lockfile.ComponentLock{}

	result := classifyComponent("curl", empty, empty)
	assert.Equal(t, changeTypeUnchanged, result.ChangeType)
}

// --- compareSources tests ---

func TestCompareSources_Changed(t *testing.T) {
	repo, fromRef, toRef := testRepoWithTwoCommits(t,
		map[string][]byte{
			"SPECS/c/curl/sources": []byte("SHA512 (curl-8.0.tar.gz) = oldsha"),
		},
		map[string][]byte{
			"SPECS/c/curl/sources": []byte("SHA512 (curl-8.1.tar.gz) = newsha"),
		},
	)

	fromTree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)

	toTree, err := resolveTree(repo, toRef)
	require.NoError(t, err)

	result, err := compareSources("/", fromTree, toTree, testSpecsDirSPECS, "curl")
	require.NoError(t, err)
	assert.True(t, result)
}

func TestCompareSources_Unchanged(t *testing.T) {
	sourcesContent := []byte("SHA512 (curl-8.0.tar.gz) = samehash")

	repo, fromRef, toRef := testRepoWithTwoCommits(t,
		map[string][]byte{"SPECS/c/curl/sources": sourcesContent},
		map[string][]byte{"SPECS/c/curl/sources": sourcesContent},
	)

	fromTree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)

	toTree, err := resolveTree(repo, toRef)
	require.NoError(t, err)

	result, err := compareSources("/", fromTree, toTree, testSpecsDirSPECS, "curl")
	require.NoError(t, err)
	assert.False(t, result)
}

func TestCompareSources_Appeared(t *testing.T) {
	repo, fromRef, toRef := testRepoWithTwoCommits(t,
		map[string][]byte{"placeholder": []byte("x")},
		map[string][]byte{
			"placeholder":          []byte("x"),
			"SPECS/c/curl/sources": []byte("SHA512 (curl-8.0.tar.gz) = hash"),
		},
	)

	fromTree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)

	toTree, err := resolveTree(repo, toRef)
	require.NoError(t, err)

	result, err := compareSources("/", fromTree, toTree, testSpecsDirSPECS, "curl")
	require.NoError(t, err)
	assert.True(t, result, "sources file appeared")
}

func TestCompareSources_NoSourcesAtEitherRef(t *testing.T) {
	repo, fromRef, toRef := testRepoWithTwoCommits(t,
		map[string][]byte{"placeholder": []byte("x")},
		map[string][]byte{"placeholder": []byte("x")},
	)

	fromTree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)

	toTree, err := resolveTree(repo, toRef)
	require.NoError(t, err)

	result, err := compareSources("/", fromTree, toTree, testSpecsDirSPECS, "curl")
	require.NoError(t, err)
	assert.False(t, result, "no sources at either ref")
}

func TestClassifyAndCompareSources_UnchangedSkipsSourcesComparison(t *testing.T) {
	repo, fromRef, toRef := testRepoWithTwoCommits(t,
		map[string][]byte{
			"SPECS/c/curl/sources": []byte("SHA512 (curl-1.tar.gz) = aaa"),
		},
		map[string][]byte{
			"SPECS/c/curl/sources": []byte("SHA512 (curl-2.tar.gz) = bbb"),
		},
	)

	fromTree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)
	toTree, err := resolveTree(repo, toRef)
	require.NoError(t, err)

	locks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:same"},
	}
	result, include, err := classifyAndCompareSources(
		"curl",
		locks,
		locks,
		&changedContext{repoRoot: "/", renderedSpecsDir: "/SPECS"},
		fromTree,
		toTree,
		classifyOpts{includeUnchanged: true},
	)
	require.NoError(t, err)
	assert.True(t, include)
	assert.Equal(t, changeTypeUnchanged, result.ChangeType)
	assert.False(t, result.SourcesChange)
}

// --- Multi-component batch test ---

func TestMultiComponentBatch(t *testing.T) {
	curlFrom := lockfile.ComponentLock{InputFingerprint: "sha256:curl-v1"}
	curlTo := lockfile.ComponentLock{InputFingerprint: "sha256:curl-v2"}
	bashLock := lockfile.ComponentLock{InputFingerprint: "sha256:bash-v1"}
	sedFrom := lockfile.ComponentLock{InputFingerprint: "sha256:sed-v1"}
	sedTo := lockfile.ComponentLock{InputFingerprint: "sha256:sed-v2"}

	fromLocks := map[string]lockfile.ComponentLock{
		"curl": curlFrom,
		"bash": bashLock,
		"sed":  sedFrom,
	}

	toLocks := map[string]lockfile.ComponentLock{
		"curl": curlTo,
		"bash": bashLock,
		"sed":  sedTo,
	}

	curlResult := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeChanged, curlResult.ChangeType)

	bashResult := classifyComponent("bash", fromLocks, toLocks)
	assert.Equal(t, changeTypeUnchanged, bashResult.ChangeType)

	sedResult := classifyComponent("sed", fromLocks, toLocks)
	assert.Equal(t, changeTypeChanged, sedResult.ChangeType)
}

// --- Incremental updates test ---

func TestIncrementalUpdates(t *testing.T) {
	lockV1 := makeLock(t, "sha256:v1", "aaa")
	lockV2 := makeLock(t, "sha256:v2", "bbb")
	lockV3 := makeLock(t, "sha256:v3", "ccc")

	repo, hashes := testRepoWithCommits(t, []testRepoCommit{
		{files: map[string][]byte{
			"locks/curl.lock":      lockV1,
			"SPECS/c/curl/sources": []byte("SHA512 (curl-7.0.tar.gz) = old"),
		}},
		{files: map[string][]byte{
			"locks/curl.lock":      lockV2,
			"SPECS/c/curl/sources": []byte("SHA512 (curl-8.0.tar.gz) = mid"),
		}},
		{files: map[string][]byte{
			"locks/curl.lock":      lockV3,
			"SPECS/c/curl/sources": []byte("SHA512 (curl-8.1.tar.gz) = new"),
		}},
	})

	tests := []struct {
		name          string
		fromIdx       int
		toIdx         int
		changeType    string
		sourcesChange bool
	}{
		{"v1-v2", 0, 1, changeTypeChanged, true},
		{"v2-v3", 1, 2, changeTypeChanged, true},
		{"v1-v3 skip middle", 0, 2, changeTypeChanged, true},
		{"v2-v2 same ref", 1, 1, changeTypeUnchanged, false},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			fromLocks, readErr := lockfile.ReadAllAtCommit(repo, hashes[testCase.fromIdx], "locks")
			require.NoError(t, readErr)

			toLocks, readErr := lockfile.ReadAllAtCommit(repo, hashes[testCase.toIdx], "locks")
			require.NoError(t, readErr)

			result := classifyComponent("curl", fromLocks, toLocks)
			assert.Equal(t, testCase.changeType, result.ChangeType, "changeType")

			fromTree, treeErr := resolveTree(repo, hashes[testCase.fromIdx])
			require.NoError(t, treeErr)

			toTree, treeErr := resolveTree(repo, hashes[testCase.toIdx])
			require.NoError(t, treeErr)

			srcChange, srcErr := compareSources("/", fromTree, toTree, testSpecsDirSPECS, "curl")
			require.NoError(t, srcErr)
			assert.Equal(t, testCase.sourcesChange, srcChange, "sourcesChange")
		})
	}
}

// --- Config-only change (rebuild without re-upload) ---

func TestConfigOnlyChange(t *testing.T) {
	fromLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:config-v1"},
	}
	toLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:config-v2"},
	}

	result := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeChanged, result.ChangeType, "fingerprint changed")
}

// --- Manual bump (fingerprint changes, sources same) ---

func TestManualBumpOnly(t *testing.T) {
	fromLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:bump0"},
	}
	toLocks := map[string]lockfile.ComponentLock{
		"curl": {InputFingerprint: "sha256:bump1"},
	}

	result := classifyComponent("curl", fromLocks, toLocks)
	assert.Equal(t, changeTypeChanged, result.ChangeType, "manual bump changes fingerprint")
}

// --- resolveTree / readFileFromTree / helpers ---

func TestResolveTree(t *testing.T) {
	repo, fromRef, _ := testRepoWithTwoCommits(t,
		map[string][]byte{"file.txt": []byte("hello")},
		map[string][]byte{"file.txt": []byte("world")},
	)

	tree, err := resolveTree(repo, fromRef)
	require.NoError(t, err)
	require.NotNil(t, tree)

	content, err := readFileFromTree(tree, "file.txt")
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), content)
}

func TestResolveTree_InvalidRef(t *testing.T) {
	repo, _, _ := testRepoWithTwoCommits(t,
		map[string][]byte{"file.txt": []byte("hello")},
		map[string][]byte{"file.txt": []byte("world")},
	)

	_, err := resolveCommitHash(repo, "nonexistent-ref")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "resolving ref")
}

func TestReadFileFromTree(t *testing.T) {
	repo, ref, _ := testRepoWithTwoCommits(t,
		map[string][]byte{"SPECS/c/curl/sources": []byte("SHA512 (file) = hash")},
		map[string][]byte{"SPECS/c/curl/sources": []byte("SHA512 (file) = hash")},
	)

	tree, err := resolveTree(repo, ref)
	require.NoError(t, err)

	content, err := readFileFromTree(tree, "SPECS/c/curl/sources")
	require.NoError(t, err)
	assert.Equal(t, []byte("SHA512 (file) = hash"), content)
}

func TestReadFileFromTree_Missing(t *testing.T) {
	repo, ref, _ := testRepoWithTwoCommits(t,
		map[string][]byte{"placeholder": []byte("x")},
		map[string][]byte{"placeholder": []byte("x")},
	)

	tree, err := resolveTree(repo, ref)
	require.NoError(t, err)

	_, err = readFileFromTree(tree, "nonexistent/path")
	require.Error(t, err)
}

func TestReadFileFromTreeSafe_NotFound(t *testing.T) {
	repo, ref, _ := testRepoWithTwoCommits(t,
		map[string][]byte{"placeholder": []byte("x")},
		map[string][]byte{"placeholder": []byte("x")},
	)

	tree, err := resolveTree(repo, ref)
	require.NoError(t, err)

	_, notFound, readErr := readFileFromTreeSafe(tree, "nonexistent/path")
	require.NoError(t, readErr)
	assert.True(t, notFound)
}

// --- classifyComponent table-driven ---

func TestClassifyComponent_TableDriven(t *testing.T) {
	lockA := lockfile.ComponentLock{InputFingerprint: "sha256:aaa"}
	lockB := lockfile.ComponentLock{InputFingerprint: "sha256:bbb"}

	tests := []struct {
		name           string
		fromLocks      map[string]lockfile.ComponentLock
		toLocks        map[string]lockfile.ComponentLock
		wantChangeType string
	}{
		{
			name:           "both present, fingerprint changed",
			fromLocks:      map[string]lockfile.ComponentLock{"curl": lockA},
			toLocks:        map[string]lockfile.ComponentLock{"curl": lockB},
			wantChangeType: changeTypeChanged,
		},
		{
			name:           "both present, fingerprint same",
			fromLocks:      map[string]lockfile.ComponentLock{"curl": lockA},
			toLocks:        map[string]lockfile.ComponentLock{"curl": lockA},
			wantChangeType: changeTypeUnchanged,
		},
		{
			name:           "added",
			fromLocks:      map[string]lockfile.ComponentLock{},
			toLocks:        map[string]lockfile.ComponentLock{"curl": lockA},
			wantChangeType: changeTypeAdded,
		},
		{
			name:           "deleted",
			fromLocks:      map[string]lockfile.ComponentLock{"curl": lockA},
			toLocks:        map[string]lockfile.ComponentLock{},
			wantChangeType: changeTypeDeleted,
		},
		{
			name:           "never existed",
			fromLocks:      map[string]lockfile.ComponentLock{},
			toLocks:        map[string]lockfile.ComponentLock{},
			wantChangeType: changeTypeUnchanged,
		},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			result := classifyComponent("curl", testCase.fromLocks, testCase.toLocks)
			assert.Equal(t, testCase.wantChangeType, result.ChangeType)
		})
	}
}
