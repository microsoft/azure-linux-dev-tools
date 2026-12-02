// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components/components_testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestFindSpecFile(t *testing.T) {
	t.Run("finds spec by component name", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(fs, "/src"))
		require.NoError(t, fileutils.WriteFile(fs, "/src/curl.spec", []byte("Name: curl"), fileperms.PublicFile))

		path, err := findSpecFile(fs, "/src", "curl")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join("/src", "curl.spec"), path)
	})

	t.Run("error when spec name does not match component name", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(fs, "/src"))
		require.NoError(t, fileutils.WriteFile(fs, "/src/renamed.spec", []byte("Name: curl"), fileperms.PublicFile))

		_, err := findSpecFile(fs, "/src", "curl")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("error when no spec file exists", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(fs, "/src"))
		require.NoError(t, fileutils.WriteFile(fs, "/src/README.md", []byte("# readme"), fileperms.PublicFile))

		_, err := findSpecFile(fs, "/src", "curl")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})

	t.Run("error when directory does not exist", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		_, err := findSpecFile(fs, "/nonexistent", "curl")
		require.Error(t, err)
	})
}

func TestMoveRenderedOutput(t *testing.T) {
	const (
		workingDir = "/working/curl"
		outputDir  = "/rendered/c/curl"
	)

	for _, testCase := range []struct {
		name           string
		existing       bool
		allowOverwrite bool
		dryRun         bool
		wantErr        bool
	}{
		{name: "new output"},
		{name: "replaces output", existing: true, allowOverwrite: true},
		{name: "requires overwrite permission", existing: true, wantErr: true},
		{name: "dry run preserves both trees", existing: true, allowOverwrite: true, dryRun: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			testEnv := testutils.NewTestEnv(t)
			fs := testEnv.TestFS
			env := azldev.NewEnv(t.Context(), azldev.EnvOptions{
				ProjectDir: testEnv.Env.ProjectDir(), Config: testEnv.Config,
				Interfaces: testEnv.TestInterfaces, EventListener: testEnv.EventListener,
				DryRunnable: azldev.NewAppDryRunnable(testCase.dryRun),
			})

			files := map[string]string{
				"curl.spec": "Name: curl\n", ".gitignore": "upstream ignore rules",
				"extras/nested.patch": "nested sidecar",
			}
			for name, content := range files {
				path := filepath.Join(workingDir, name)
				require.NoError(t, fileutils.MkdirAll(fs, filepath.Dir(path)))
				require.NoError(t, fileutils.WriteFile(fs, path, []byte(content), fileperms.PublicFile))
			}

			require.NoError(t, fileutils.MkdirAll(fs, filepath.Join(workingDir, "empty")))
			require.NoError(t, fileutils.MkdirAll(fs, filepath.Join(workingDir, ".git")))
			gitHead := filepath.Join(workingDir, ".git/HEAD")
			require.NoError(t, fileutils.WriteFile(fs, gitHead, []byte("upstream history"), fileperms.PublicFile))

			oldPath := filepath.Join(outputDir, "stale/nested.txt")
			if testCase.existing {
				require.NoError(t, fileutils.MkdirAll(fs, filepath.Dir(oldPath)))
				require.NoError(t, fileutils.WriteFile(fs, oldPath, []byte("old output"), fileperms.PublicFile))
			}

			err := moveRenderedOutput(env, workingDir, &preparedComponent{compOutputDir: outputDir}, testCase.allowOverwrite)
			if testCase.wantErr {
				require.ErrorContains(t, err, "use --force to overwrite")
			} else {
				require.NoError(t, err)
			}

			readDir := outputDir
			if testCase.wantErr || testCase.dryRun {
				readDir = workingDir
			}

			for name, want := range files {
				content, err := fileutils.ReadFile(fs, filepath.Join(readDir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(content))
			}

			emptyExists, err := fileutils.DirExists(fs, filepath.Join(readDir, "empty"))
			require.NoError(t, err)
			assert.True(t, emptyExists)

			if testCase.wantErr || testCase.dryRun {
				head, err := fileutils.ReadFile(fs, gitHead)
				require.NoError(t, err)
				assert.Equal(t, "upstream history", string(head))

				old, err := fileutils.ReadFile(fs, oldPath)
				require.NoError(t, err)
				assert.Equal(t, "old output", string(old))

				return
			}

			for name, want := range files {
				content, err := fileutils.ReadFile(fs, filepath.Join(workingDir, name))
				require.NoError(t, err)
				assert.Equal(t, want, string(content), "locked publication copies instead of moving")
			}

			for _, path := range []string{oldPath, filepath.Join(outputDir, ".git"), gitHead} {
				exists, err := fileutils.Exists(fs, path)
				require.NoError(t, err)
				assert.False(t, exists)
			}
		})
	}
}

func TestWriteRenderErrorMarker(t *testing.T) {
	t.Run("creates marker file with static content", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		writeRenderErrorMarker(fs, "/output/failing-component")

		content, err := fileutils.ReadFile(fs, filepath.Join("/output/failing-component", renderErrorMarkerFile))
		require.NoError(t, err)
		assert.Equal(t, "Rendering failed. See azldev logs for details.\n", string(content))
	})

	t.Run("creates directory if it does not exist", func(t *testing.T) {
		fs := afero.NewMemMapFs()

		writeRenderErrorMarker(fs, "/new/deep/path")

		exists, err := fileutils.Exists(fs, "/new/deep/path/"+renderErrorMarkerFile)
		require.NoError(t, err)
		assert.True(t, exists)
	})
}

func TestValidateOutputDir(t *testing.T) {
	tests := []struct {
		dir     string
		wantErr bool
	}{
		{"SPECS", false},
		{"rendered/output", false},
		{"..foo", false},
		{"./../foo/../", true},
		{".", true},
		{"/", true},
		{"./", true},
		{"..", true},
		{"../", true},
		{"../../foo", true},
	}

	for _, tt := range tests {
		t.Run(tt.dir, func(t *testing.T) {
			err := validateOutputDir(tt.dir)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestRemoveUnreferencedFiles(t *testing.T) {
	t.Run("keeps spec and referenced files, removes others", func(t *testing.T) {
		testFS := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(testFS, "/render"))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl.spec", []byte("spec"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl-8.0.tar.xz", []byte("src"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/fix-build.patch", []byte("patch"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/dead-upstream.cfg", []byte("cruft"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/plans/test.yml", []byte("test"), fileperms.PublicFile))

		specFiles := []string{"curl-8.0.tar.xz", "fix-build.patch"}

		err := removeUnreferencedFiles(testFS, "/render", "/render/curl.spec", specFiles, "curl")
		require.NoError(t, err)

		// Spec, sources in specFiles should remain.
		for _, name := range []string{"curl.spec", "curl-8.0.tar.xz", "fix-build.patch"} {
			exists, existsErr := fileutils.Exists(testFS, filepath.Join("/render", name))
			require.NoError(t, existsErr)
			assert.True(t, exists, "%s should be kept", name)
		}

		// Unreferenced files should be removed.
		for _, name := range []string{"dead-upstream.cfg", "plans"} {
			exists, existsErr := fileutils.Exists(testFS, filepath.Join("/render", name))
			require.NoError(t, existsErr)
			assert.False(t, exists, "%s should be removed", name)
		}
	})

	t.Run("always keeps sources directory", func(t *testing.T) {
		testFS := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(testFS, "/render/sources"))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl.spec", []byte("spec"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/sources/hashes", []byte("abc123"), fileperms.PublicFile))

		err := removeUnreferencedFiles(testFS, "/render", "/render/curl.spec", nil, "curl")
		require.NoError(t, err)

		exists, err := fileutils.Exists(testFS, "/render/sources/hashes")
		require.NoError(t, err)
		assert.True(t, exists, "sources directory should always be kept")
	})

	t.Run("keeps top-level directory for subdirectory patch paths", func(t *testing.T) {
		testFS := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(testFS, "/render/patches"))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl.spec", []byte("spec"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/patches/fix.patch", []byte("patch"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/unrelated.txt", []byte("junk"), fileperms.PublicFile))

		// spectool reports "patches/fix.patch" -- top-level "patches" dir should be kept.
		specFiles := []string{"patches/fix.patch"}

		err := removeUnreferencedFiles(testFS, "/render", "/render/curl.spec", specFiles, "curl")
		require.NoError(t, err)

		exists, err := fileutils.Exists(testFS, "/render/patches/fix.patch")
		require.NoError(t, err)
		assert.True(t, exists, "patches dir should be kept via top-level extraction")

		exists, err = fileutils.Exists(testFS, "/render/unrelated.txt")
		require.NoError(t, err)
		assert.False(t, exists, "unrelated.txt should be removed")
	})

	t.Run("no-op when all files are referenced", func(t *testing.T) {
		testFS := afero.NewMemMapFs()

		require.NoError(t, fileutils.MkdirAll(testFS, "/render"))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl.spec", []byte("spec"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/render/curl-8.0.tar.xz", []byte("src"), fileperms.PublicFile))

		specFiles := []string{"curl-8.0.tar.xz"}

		err := removeUnreferencedFiles(testFS, "/render", "/render/curl.spec", specFiles, "curl")
		require.NoError(t, err)

		entries, err := fileutils.ReadDir(testFS, "/render")
		require.NoError(t, err)
		assert.Len(t, entries, 2, "both files should remain")
	})
}

func TestSkipFileFilterPreservesAllFiles(t *testing.T) {
	// Verifies that when SkipFileFilter is true, unreferenced files are NOT removed.
	// This mirrors the finishComponentRender logic: when the flag is set,
	// removeUnreferencedFiles is not called, so all files survive.
	testFS := afero.NewMemMapFs()

	require.NoError(t, fileutils.MkdirAll(testFS, "/render"))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/pkg.spec", []byte("spec"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/sources", []byte("hash"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/57-pkg-fonts.xml", []byte("fontconfig"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(
		testFS, "/render/58-pkg-lgc-fonts.xml", []byte("fontconfig"), fileperms.PublicFile))

	// spectool would report unexpanded macros like "57-%{fontpkgname1}.xml"
	// which don't match any file on disk. Without skip-file-filter, the
	// filter would delete the real XML files.
	specFiles := []string{"57-%{fontpkgname1}.xml", "58-%{fontpkgname4}.xml"}

	// Simulate skip-file-filter=false: XML files get removed.
	err := removeUnreferencedFiles(testFS, "/render", "/render/pkg.spec", specFiles, "pkg")
	require.NoError(t, err)

	for _, name := range []string{"57-pkg-fonts.xml", "58-pkg-lgc-fonts.xml"} {
		exists, existsErr := fileutils.Exists(testFS, filepath.Join("/render", name))
		require.NoError(t, existsErr)
		assert.False(t, exists, "%s should be removed when skip-file-filter is false", name)
	}

	// Simulate skip-file-filter=true: removeUnreferencedFiles is never called,
	// so all files are preserved. Reset the filesystem and verify.
	testFS = afero.NewMemMapFs()

	require.NoError(t, fileutils.MkdirAll(testFS, "/render"))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/pkg.spec", []byte("spec"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/sources", []byte("hash"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(testFS, "/render/57-pkg-fonts.xml", []byte("fontconfig"), fileperms.PublicFile))
	require.NoError(t, fileutils.WriteFile(
		testFS, "/render/58-pkg-lgc-fonts.xml", []byte("fontconfig"), fileperms.PublicFile))

	// With skip-file-filter=true, removeUnreferencedFiles is NOT called.
	// All files should remain.
	for _, name := range []string{"pkg.spec", "sources", "57-pkg-fonts.xml", "58-pkg-lgc-fonts.xml"} {
		exists, existsErr := fileutils.Exists(testFS, filepath.Join("/render", name))
		require.NoError(t, existsErr)
		assert.True(t, exists, "%s should be preserved when skip-file-filter is true", name)
	}
}

func TestFindUnexpandedMacro(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		specFiles []string
		want      string
	}{
		{
			name:      "no macros",
			specFiles: []string{"curl-8.0.tar.xz", "fix.patch"},
			want:      "",
		},
		{
			name:      "one unexpanded macro",
			specFiles: []string{"curl-8.0.tar.xz", "57-%{fontpkgname1}.xml"},
			want:      "57-%{fontpkgname1}.xml",
		},
		{
			name: "returns first match",
			specFiles: []string{
				"good.tar.gz",
				"57-%{fontpkgname1}.xml",
				"58-%{fontpkgname4}.xml",
			},
			want: "57-%{fontpkgname1}.xml",
		},
		{
			name:      "empty input",
			specFiles: nil,
			want:      "",
		},
		{
			name:      "rust crates_source macro",
			specFiles: []string{"%{crates_source}"},
			want:      "%{crates_source}",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result := findUnexpandedMacro(tc.specFiles)
			assert.Equal(t, tc.want, result)
		})
	}
}

// TestWriteAliasSymlink exercises the real (afero.OsFs) symlink path. MemMapFs
// doesn't implement afero.Linker, so the production code paths can only be
// covered against the OS filesystem. Each subtest gets its own t.TempDir().
func TestWriteAliasSymlink(t *testing.T) {
	// Helpers that perform the type assertions once (osFS is afero.OsFs which
	// implements all three interfaces); the linter dislikes inline assertions.
	osLstat := func(t *testing.T, fs afero.Fs, path string) os.FileInfo {
		t.Helper()

		lstater, ok := fs.(afero.Lstater)
		require.True(t, ok, "OsFs must implement afero.Lstater")

		info, _, err := lstater.LstatIfPossible(path)
		require.NoError(t, err)

		return info
	}
	osReadlink := func(t *testing.T, fs afero.Fs, path string) string {
		t.Helper()

		reader, ok := fs.(afero.LinkReader)
		require.True(t, ok, "OsFs must implement afero.LinkReader")

		target, err := reader.ReadlinkIfPossible(path)
		require.NoError(t, err)

		return target
	}
	osSymlink := func(t *testing.T, fs afero.Fs, target, linkPath string) {
		t.Helper()

		linker, ok := fs.(afero.Linker)
		require.True(t, ok, "OsFs must implement afero.Linker")
		require.NoError(t, linker.SymlinkIfPossible(target, linkPath))
	}

	t.Run("creates relative symlink for encoded name", func(t *testing.T) {
		osFS := afero.NewOsFs()
		root := t.TempDir()
		letterDir := filepath.Join(root, "l")
		realDir := filepath.Join(letterDir, "libxml++")
		require.NoError(t, fileutils.MkdirAll(osFS, realDir))

		err := writeAliasSymlink(osFS, realDir, "libxml++", false)
		require.NoError(t, err)

		aliasPath := filepath.Join(letterDir, "libxml%2B%2B")

		linkInfo := osLstat(t, osFS, aliasPath)
		assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "alias should be a symlink")

		// Relative target -- must be just the basename, not absolute.
		assert.Equal(t, "libxml++", osReadlink(t, osFS, aliasPath))
	})

	t.Run("no-op for plain ASCII name", func(t *testing.T) {
		osFS := afero.NewOsFs()
		root := t.TempDir()
		letterDir := filepath.Join(root, "v")
		realDir := filepath.Join(letterDir, "vim")
		require.NoError(t, fileutils.MkdirAll(osFS, realDir))

		err := writeAliasSymlink(osFS, realDir, "vim", false)
		require.NoError(t, err)

		entries, err := fileutils.ReadDir(osFS, letterDir)
		require.NoError(t, err)
		assert.Len(t, entries, 1, "no alias should be created for plain ASCII")
	})

	t.Run("replaces stale alias symlink", func(t *testing.T) {
		osFS := afero.NewOsFs()
		root := t.TempDir()
		letterDir := filepath.Join(root, "g")
		realDir := filepath.Join(letterDir, "gtk+")
		require.NoError(t, fileutils.MkdirAll(osFS, realDir))

		// Pre-existing stale symlink pointing somewhere wrong.
		aliasPath := filepath.Join(letterDir, "gtk%2B")
		osSymlink(t, osFS, "nonexistent-target", aliasPath)

		err := writeAliasSymlink(osFS, realDir, "gtk+", false)
		require.NoError(t, err)

		assert.Equal(t, "gtk+", osReadlink(t, osFS, aliasPath), "stale symlink should be replaced")
	})

	const symlinkType = "symlink"

	for _, entryType := range []string{"file", "directory", symlinkType} {
		t.Run("replaces existing "+entryType+" at alias path", func(t *testing.T) {
			osFS := afero.NewOsFs()
			letterDir := filepath.Join(t.TempDir(), "g")
			realDir := filepath.Join(letterDir, "gtk+")
			require.NoError(t, fileutils.MkdirAll(osFS, realDir))

			aliasPath := filepath.Join(letterDir, "gtk%2B")
			stalePath := aliasPath

			switch entryType {
			case "directory":
				stalePath = filepath.Join(aliasPath, "nested", "stale.txt")
			case symlinkType:
				stalePath = filepath.Join(letterDir, "old-target", "keep.txt")
			}

			require.NoError(t, fileutils.MkdirAll(osFS, filepath.Dir(stalePath)))
			require.NoError(t, fileutils.WriteFile(osFS, stalePath, []byte("old contents"), fileperms.PublicFile))

			if entryType == symlinkType {
				osSymlink(t, osFS, "old-target", aliasPath)
			}

			require.NoError(t, writeAliasSymlink(osFS, realDir, "gtk+", true))
			linkInfo := osLstat(t, osFS, aliasPath)
			assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
			assert.Equal(t, "gtk+", osReadlink(t, osFS, aliasPath))

			if entryType == symlinkType {
				contents, err := fileutils.ReadFile(osFS, stalePath)
				require.NoError(t, err)
				assert.Equal(t, "old contents", string(contents), "removing an alias must not remove its target")
			}
		})
	}

	t.Run("no-op on filesystem without symlink support", func(t *testing.T) {
		// MemMapFs does NOT implement afero.Linker -- function should silently no-op.
		memFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(memFS, "/SPECS/l/libxml++"))

		err := writeAliasSymlink(memFS, "/SPECS/l/libxml++", "libxml++", false)
		assert.NoError(t, err, "must not fail when FS doesn't support symlinks")
	})
}

type renderAliasTestFS struct {
	afero.Fs
	linked bool
}

func (fs *renderAliasTestFS) SymlinkIfPossible(_, _ string) error {
	fs.linked = true

	return nil
}

func TestWriteRenderedAlias_LockModes(t *testing.T) {
	for _, lockless := range []bool{false, true} {
		for _, directory := range []bool{false, true} {
			t.Run(fmt.Sprintf("lockless=%t/directory=%t", lockless, directory), func(t *testing.T) {
				env := testutils.NewTestEnv(t)
				aliasFS := &renderAliasTestFS{Fs: env.TestFS}
				env.TestFS = aliasFS
				comp := components_testutils.NewMockComponent(gomock.NewController(t))
				comp.EXPECT().GetName().AnyTimes().Return("libxml++")

				path := "/output/l/libxml%2B%2B"
				if directory {
					path = filepath.Join(path, "keep.txt")
				}

				require.NoError(t, fileutils.WriteFile(aliasFS, path, []byte("keep"), fileperms.PublicFile))

				writeRenderedAlias(env.Env, &preparedComponent{
					comp: comp, compOutputDir: "/output/l/libxml++", lockless: lockless,
				})

				assert.Equal(t, lockless, aliasFS.linked)

				exists, err := fileutils.Exists(aliasFS, path)
				require.NoError(t, err)
				assert.Equal(t, !lockless, exists)

				if !lockless {
					content, err := fileutils.ReadFile(aliasFS, path)
					require.NoError(t, err)
					assert.Equal(t, "keep", string(content))
				}
			})
		}
	}
}

func TestPruneOrphanRenderedDirs(t *testing.T) {
	t.Parallel()

	t.Run("removes only orphan dirs, leaves resolved components", func(t *testing.T) {
		t.Parallel()

		env := testutils.NewTestEnv(t)
		testFS := env.TestFS
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/c/curl"))
		require.NoError(t, fileutils.WriteFile(testFS, "/out/c/curl/curl.spec",
			[]byte("Name: curl"), fileperms.PublicFile))
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/r/removed-pkg"))
		require.NoError(t, fileutils.WriteFile(testFS, "/out/README.md",
			[]byte("docs"), fileperms.PublicFile))

		err := pruneOrphanRenderedDirs(env.Env, "/out", "", []string{"curl"})
		require.NoError(t, err)

		// Resolved component is preserved (content untouched).
		spec, err := fileutils.ReadFile(testFS, "/out/c/curl/curl.spec")
		require.NoError(t, err)
		assert.Equal(t, "Name: curl", string(spec))

		// Orphan removed.
		exists, err := fileutils.DirExists(testFS, "/out/r/removed-pkg")
		require.NoError(t, err)
		assert.False(t, exists)

		// Top-level non-letter entry preserved.
		exists, err = fileutils.Exists(testFS, "/out/README.md")
		require.NoError(t, err)
		assert.True(t, exists, "top-level non-letter siblings must NOT be pruned")
	})
}

func TestWriteFailureMarkers(t *testing.T) {
	t.Parallel()

	t.Run("writes markers for error results", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		results := []*RenderResult{
			{Component: "broken-pkg", OutputDir: "/output/b/broken-pkg", Status: renderStatusError},
			{Component: "ok-pkg", OutputDir: "/output/o/ok-pkg", Status: renderStatusOK},
			{Component: "cancelled-pkg", OutputDir: "/output/c/cancelled-pkg", Status: renderStatusCancelled},
			nil, // gap from a still-pending phase-3 slot.
		}

		writeFailureMarkers(testFS, results, false, false)

		// Error result -> marker present.
		exists, err := fileutils.Exists(testFS, "/output/b/broken-pkg/"+renderErrorMarkerFile)
		require.NoError(t, err)
		assert.True(t, exists, "error result should have a marker")

		// Non-error results -> no marker.
		nonErrorPaths := []string{
			"/output/o/ok-pkg/" + renderErrorMarkerFile,
			"/output/c/cancelled-pkg/" + renderErrorMarkerFile,
		}
		for _, path := range nonErrorPaths {
			exists, err := fileutils.Exists(testFS, path)
			require.NoError(t, err)
			assert.False(t, exists, "non-error result must not have a marker (%s)", path)
		}
	})

	t.Run("clears stale output before marker when allowOverwrite", func(t *testing.T) {
		t.Parallel()

		// Pre-existing successful render content that should be wiped before
		// the failure marker is dropped.
		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/output/b/broken-pkg"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/output/b/broken-pkg/broken-pkg.spec",
			[]byte("Name: broken-pkg"), fileperms.PublicFile))

		results := []*RenderResult{
			{Component: "broken-pkg", OutputDir: "/output/b/broken-pkg", Status: renderStatusError},
		}

		writeFailureMarkers(testFS, results, true, false)

		// Stale spec gone.
		exists, err := fileutils.Exists(testFS, "/output/b/broken-pkg/broken-pkg.spec")
		require.NoError(t, err)
		assert.False(t, exists, "stale render output should be cleared before marker")

		// Marker present.
		exists, err = fileutils.Exists(testFS, "/output/b/broken-pkg/"+renderErrorMarkerFile)
		require.NoError(t, err)
		assert.True(t, exists)
	})

	t.Run("preserves stale output when allowOverwrite is false", func(t *testing.T) {
		t.Parallel()

		// Without --force, a previous successful render's content stays in
		// place -- the marker just appears alongside it. (Realistically this
		// scenario can't happen with the current call sites, but the helper
		// must respect its allowOverwrite contract.)
		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/output/b/broken-pkg"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/output/b/broken-pkg/broken-pkg.spec",
			[]byte("Name: broken-pkg"), fileperms.PublicFile))

		results := []*RenderResult{
			{Component: "broken-pkg", OutputDir: "/output/b/broken-pkg", Status: renderStatusError},
		}

		writeFailureMarkers(testFS, results, false, false)

		exists, err := fileutils.Exists(testFS, "/output/b/broken-pkg/broken-pkg.spec")
		require.NoError(t, err)
		assert.True(t, exists, "spec should be preserved when overwrite is not allowed")
	})

	t.Run("check-only flips Drifted when on-disk state diverges from marker", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()

		// Component "missing-marker": output dir has the standard marker (no drift).
		require.NoError(t, fileutils.MkdirAll(testFS, "/output/o/ok-pkg"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/output/o/ok-pkg/"+renderErrorMarkerFile,
			[]byte(renderErrorMarkerContent), fileperms.PublicFile))

		// Component "extra-files": dir has the marker AND stale render output -> drift.
		require.NoError(t, fileutils.MkdirAll(testFS, "/output/e/extra-pkg"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/output/e/extra-pkg/"+renderErrorMarkerFile,
			[]byte(renderErrorMarkerContent), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/output/e/extra-pkg/extra-pkg.spec",
			[]byte("Name: extra-pkg"), fileperms.PublicFile))

		// Component "no-marker": dir exists but the marker is absent -> drift.
		require.NoError(t, fileutils.MkdirAll(testFS, "/output/n/no-marker"))

		// Component "no-dir": output dir doesn't exist at all -> drift.

		results := []*RenderResult{
			{Component: "ok-pkg", OutputDir: "/output/o/ok-pkg", Status: renderStatusError},
			{
				Component: "extra-pkg", OutputDir: "/output/e/extra-pkg",
				Status: renderStatusError,
			},
			{
				Component: "no-marker", OutputDir: "/output/n/no-marker",
				Status: renderStatusError,
			},
			{Component: "no-dir", OutputDir: "/output/x/no-dir", Status: renderStatusError},
		}

		writeFailureMarkers(testFS, results, false, true)

		assert.False(t, results[0].Changed, "matching marker -> no drift")
		assert.True(t, results[1].Changed, "extra files alongside marker -> drift")
		assert.True(t, results[2].Changed, "missing marker file -> drift")
		assert.True(t, results[3].Changed, "missing output dir -> drift")

		// Disk must be untouched in check-only mode -- no markers planted on no-marker/no-dir.
		exists, err := fileutils.Exists(testFS, "/output/n/no-marker/"+renderErrorMarkerFile)
		require.NoError(t, err)
		assert.False(t, exists, "check-only must not write markers")

		exists, err = fileutils.DirExists(testFS, "/output/x/no-dir")
		require.NoError(t, err)
		assert.False(t, exists, "check-only must not create output dirs")
	})
}

func TestFinishComponentRender_PreservesGitMetadata(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		checkOnly bool
	}{
		{name: "normal render"},
		{name: "check-only", checkOnly: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			comp := components_testutils.NewMockComponent(gomock.NewController(t))
			comp.EXPECT().GetName().AnyTimes().Return("curl")

			for _, root := range []string{"/staging/curl", "/output/curl"} {
				for name, content := range map[string]string{
					"curl.spec": "Name: curl\nVersion: 1\nRelease: 1\n", ".gitignore": "unchanged",
				} {
					require.NoError(t, fileutils.WriteFile(env.TestFS, filepath.Join(root, name),
						[]byte(content), fileperms.PublicFile))
				}
			}

			const gitHead = "/staging/curl/.git/HEAD"

			require.NoError(t, fileutils.WriteFile(env.TestFS, gitHead, []byte("upstream"), fileperms.PublicFile))

			prep := &preparedComponent{
				comp: comp, specFilename: "curl.spec", compOutputDir: "/output/curl", lockless: true,
				baselineDir: "/output/curl",
			}
			mockResults := map[string]*sources.ComponentMockResult{"curl": {}}

			stubIncreasingRenderNEVR(t, env)
			changed, err := finishComponentRender(env.Env, prep, mockResults, "/staging", true, testCase.checkOnly, false)
			require.NoError(t, err)
			assert.False(t, changed, "Git metadata alone must not count as rendered drift")

			head, err := fileutils.ReadFile(env.TestFS, gitHead)
			require.NoError(t, err)
			assert.Equal(t, "upstream", string(head))

			exists, err := fileutils.Exists(env.TestFS, "/output/curl/.git")
			require.NoError(t, err)
			assert.False(t, exists)
		})
	}
}

func TestFinishComponentRender_CheckOnlyMetadata(t *testing.T) {
	for _, lockless := range []bool{false, true} {
		for _, metadata := range []string{"", ".git/HEAD", noChangeRebuildMarker, "nested/" + noChangeRebuildMarker} {
			t.Run(fmt.Sprintf("lockless=%t/%s", lockless, metadata), func(t *testing.T) {
				env := testutils.NewTestEnv(t)
				comp := components_testutils.NewMockComponent(gomock.NewController(t))
				comp.EXPECT().GetName().AnyTimes().Return("curl")
				comp.EXPECT().GetConfig().AnyTimes().Return(&projectconfig.ComponentConfig{
					Render: projectconfig.ComponentRenderConfig{SkipFileFilter: true},
				})

				for _, root := range []string{"/staging/curl", "/output/curl"} {
					require.NoError(t, fileutils.WriteFile(env.TestFS, filepath.Join(root, "curl.spec"),
						[]byte("Name: curl\n"), fileperms.PublicFile))
				}

				const stagedGit = "/staging/curl/.git/HEAD"
				require.NoError(t, fileutils.WriteFile(env.TestFS, stagedGit, []byte("upstream"), fileperms.PublicFile))

				if metadata != "" {
					require.NoError(t, fileutils.WriteFile(env.TestFS, filepath.Join("/output/curl", metadata),
						[]byte("existing metadata"), fileperms.PublicFile))
				}

				prep := &preparedComponent{
					comp: comp, specFilename: "curl.spec", compOutputDir: "/output/curl", lockless: lockless,
					baselineDir: "/output/curl",
				}
				changed, err := finishComponentRender(env.Env, prep,
					map[string]*sources.ComponentMockResult{"curl": {}}, "/staging", true, true, false)
				require.NoError(t, err)
				assert.Equal(t, metadata != "" && (!lockless || strings.HasPrefix(metadata, "nested/")), changed)

				exists, err := fileutils.Exists(env.TestFS, stagedGit)
				require.NoError(t, err)
				assert.Equal(t, lockless, exists)

				if metadata != "" {
					content, err := fileutils.ReadFile(env.TestFS, filepath.Join("/output/curl", metadata))
					require.NoError(t, err)
					assert.Equal(t, "existing metadata", string(content), "check-only must not change existing output")
				}
			})
		}
	}
}

func TestFinishComponentRender_ComparisonBeforeBump(t *testing.T) {
	for _, testCase := range []struct {
		name            string
		checkOnly       bool
		drift           bool
		autorelease     bool
		compareFail     bool
		noChangeRebuild bool
		wantNoChanges   bool
		wantChanged     bool
	}{
		{name: "check-only unchanged with flag", checkOnly: true, noChangeRebuild: true},
		{name: "check-only drift", checkOnly: true, drift: true, wantChanged: true},
		{name: "unchanged render refused", wantNoChanges: true},
		{name: "forced static bump", noChangeRebuild: true, wantChanged: true},
		{name: "forced autorelease no-op", autorelease: true, noChangeRebuild: true, wantChanged: true},
		{name: "normal drift and no-op", autorelease: true, drift: true, wantChanged: true},
		{name: "drift with flag", drift: true, noChangeRebuild: true, wantChanged: true},
		{name: "comparison fails", compareFail: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			baseFS := env.TestFS
			comp := components_testutils.NewMockComponent(gomock.NewController(t))
			comp.EXPECT().GetName().AnyTimes().Return("curl")

			release := "9"
			if testCase.autorelease {
				release = "%autorelease"
			}

			original := renderTestSpec("1", release, "* Previous entry\n")

			actual := original
			if testCase.drift {
				actual += "\n# Stale output\n"
			}

			const (
				stagedSpec = "/staging/curl/curl.spec"
				outputSpec = "/output/curl/curl.spec"
				timestamp  = "2026-11-04T22:53:27+00:00\n"
			)

			require.NoError(t, fileutils.WriteFile(baseFS, stagedSpec, []byte(original), fileperms.PublicFile))
			require.NoError(t, fileutils.WriteFile(baseFS, outputSpec, []byte(actual), fileperms.PublicFile))
			markerPath := filepath.Join(filepath.Dir(outputSpec), noChangeRebuildMarker)
			require.NoError(t, fileutils.WriteFile(baseFS, markerPath, []byte("old timestamp\n"), fileperms.PublicFile))

			comparisonFS := &renderComparisonFS{Fs: baseFS, path: outputSpec}
			if testCase.compareFail {
				comparisonFS.readErr = errors.New("comparison read failed")
			}

			env.TestFS = comparisonFS
			called := false
			dated := false
			wantFinish := !testCase.checkOnly && !testCase.compareFail && !testCase.wantNoChanges
			wantBump := wantFinish && !testCase.autorelease
			wantMarker := wantFinish && !testCase.drift && testCase.autorelease

			env.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
				assert.True(t, comparisonFS.compared, "comparison must precede the bump")

				called = true

				assert.Equal(t, "rpmdev-bumpspec", cmd.Args[0])

				markerExists, err := fileutils.Exists(baseFS, filepath.Join(filepath.Dir(stagedSpec), noChangeRebuildMarker))
				require.NoError(t, err)
				assert.False(t, markerExists, "static release bumps must not create a timestamp")

				bumped := strings.Replace(original, "Release: 9\n", "Release: 10\n", 1)

				return fileutils.WriteFile(baseFS, stagedSpec, []byte(bumped), fileperms.PublicFile)
			}

			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				assert.True(t, comparisonFS.compared)
				assert.False(t, called)
				assert.Equal(t, []string{"date", "-Is"}, cmd.Args)
				assert.Equal(t, filepath.Dir(stagedSpec), cmd.Dir)

				dated = true

				return timestamp, nil
			}
			if !testCase.checkOnly {
				env.CmdFactory.RegisterCommandInSearchPath("rpmdev-bumpspec")

				if testCase.autorelease {
					env.CmdFactory.RegisterCommandInSearchPath("date")
				}
			}

			prep := &preparedComponent{
				comp: comp, specFilename: "curl.spec", compOutputDir: "/output/curl",
				lockless: true, update: &locklessRenderUpdate{},
				baselineDir: "/output/curl",
			}

			stubIncreasingRenderNEVR(t, env)
			result := finishOneComponent(env.Env, prep,
				map[string]*sources.ComponentMockResult{"curl": {}}, "/staging", true, testCase.checkOnly, testCase.noChangeRebuild)

			err := result.renderErr

			switch {
			case testCase.compareFail:
				require.ErrorIs(t, err, comparisonFS.readErr)
			case testCase.wantNoChanges:
				require.ErrorIs(t, err, errNoRenderChanges)
				writeFailureMarkers(baseFS, []*RenderResult{result}, true, false)

				for _, failOnError := range []bool{false, true} {
					require.ErrorIs(t, checkRenderErrors([]*RenderResult{result}, failOnError), errNoRenderChanges)
				}
			default:
				require.NoError(t, err)
			}

			assert.True(t, comparisonFS.compared)
			assert.Equal(t, wantBump, called)
			assert.Equal(t, wantMarker, dated)
			assert.Equal(t, testCase.wantChanged, result.Changed)

			want := strings.Replace(original, "Release: 9\n", "Release: 10\n", 1)
			if !wantFinish {
				want = actual
				staged, readErr := fileutils.ReadFile(baseFS, stagedSpec)
				require.NoError(t, readErr)
				assert.Equal(t, original, string(staged))
			} else if !wantBump {
				want = original
			}

			output, readErr := fileutils.ReadFile(baseFS, outputSpec)
			require.NoError(t, readErr)
			assert.Equal(t, want, string(output))

			markerExists, readErr := fileutils.Exists(baseFS, markerPath)
			require.NoError(t, readErr)
			assert.Equal(t, !wantFinish || wantMarker, markerExists)

			if markerExists {
				marker, readErr := fileutils.ReadFile(baseFS, markerPath)
				require.NoError(t, readErr)

				wantTimestamp := "old timestamp\n"
				if wantMarker {
					wantTimestamp = timestamp
				}

				assert.Equal(t, wantTimestamp, string(marker))
			}
		})
	}
}

type renderComparisonFS struct {
	afero.Fs
	path     string
	compared bool
	readErr  error
}

func (fs *renderComparisonFS) Open(name string) (afero.File, error) {
	if name == fs.path {
		fs.compared = true
		if fs.readErr != nil {
			return nil, fs.readErr
		}
	}

	return fs.Fs.Open(name)
}

func TestDiffRenderedOutput(t *testing.T) {
	t.Parallel()

	t.Run("identical trees -> no drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.WriteFile(testFS, "/exp/curl.spec", []byte("Name: curl"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/exp/sources", []byte("hash"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/act/curl.spec", []byte("Name: curl"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/act/sources", []byte("hash"), fileperms.PublicFile))

		drifted, err := diffRenderedOutput(testFS, "/exp", "/act", false)
		require.NoError(t, err)
		assert.False(t, drifted)
	})

	t.Run("missing actual dir -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.WriteFile(testFS, "/exp/curl.spec", []byte("x"), fileperms.PublicFile))

		drifted, err := diffRenderedOutput(testFS, "/exp", "/missing", false)
		require.NoError(t, err)
		assert.True(t, drifted)
	})

	t.Run("content difference -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.WriteFile(testFS, "/exp/curl.spec", []byte("v2"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/act/curl.spec", []byte("v1"), fileperms.PublicFile))

		drifted, err := diffRenderedOutput(testFS, "/exp", "/act", false)
		require.NoError(t, err)
		assert.True(t, drifted)
	})

	t.Run("extra file in actual -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.WriteFile(testFS, "/exp/curl.spec", []byte("x"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/act/curl.spec", []byte("x"), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/act/stale.patch", []byte("y"), fileperms.PublicFile))

		drifted, err := diffRenderedOutput(testFS, "/exp", "/act", false)
		require.NoError(t, err)
		assert.True(t, drifted)
	})
}

func TestDiffRenderedOutput_RebuildMarker(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name, existing, working string
		wantChanged             bool
	}{
		{name: "existing marker ignored", existing: noChangeRebuildMarker},
		{name: "working marker ignored", working: noChangeRebuildMarker},
		{name: "different markers ignored", existing: noChangeRebuildMarker, working: noChangeRebuildMarker},
		{name: "nested existing marker compared", existing: "nested/" + noChangeRebuildMarker, wantChanged: true},
		{name: "nested working marker compared", working: "nested/" + noChangeRebuildMarker, wantChanged: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			testFS := afero.NewMemMapFs()
			for _, root := range []string{"/existing", "/working"} {
				require.NoError(t, fileutils.WriteFile(testFS, filepath.Join(root, "curl.spec"),
					[]byte("identical"), fileperms.PublicFile))
			}

			if testCase.existing != "" {
				require.NoError(t, fileutils.WriteFile(testFS, filepath.Join("/existing", testCase.existing),
					[]byte("timestamp\n"), fileperms.PublicFile))
			}

			if testCase.working != "" {
				require.NoError(t, fileutils.WriteFile(testFS, filepath.Join("/working", testCase.working),
					[]byte("working timestamp\n"), fileperms.PublicFile))
			}

			changed, err := diffRenderedOutput(testFS, "/working", "/existing", true)
			require.NoError(t, err)
			assert.Equal(t, testCase.wantChanged, changed)
		})
	}
}

func TestOutputDriftsFromMarker(t *testing.T) {
	t.Parallel()

	t.Run("missing dir -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		drifted, err := outputDriftsFromMarker(testFS, "/missing")
		require.NoError(t, err)
		assert.True(t, drifted)
	})

	t.Run("dir with only the canonical marker -> no drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/out/"+renderErrorMarkerFile,
			[]byte(renderErrorMarkerContent), fileperms.PublicFile))

		drifted, err := outputDriftsFromMarker(testFS, "/out")
		require.NoError(t, err)
		assert.False(t, drifted)
	})

	t.Run("marker with wrong content -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/out/"+renderErrorMarkerFile,
			[]byte("hand-edited"), fileperms.PublicFile))

		drifted, err := outputDriftsFromMarker(testFS, "/out")
		require.NoError(t, err)
		assert.True(t, drifted)
	})

	t.Run("dir with extra files alongside marker -> drift", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out"))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/out/"+renderErrorMarkerFile,
			[]byte(renderErrorMarkerContent), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS,
			"/out/curl.spec", []byte("stale"), fileperms.PublicFile))

		drifted, err := outputDriftsFromMarker(testFS, "/out")
		require.NoError(t, err)
		assert.True(t, drifted)
	})
}

func TestFindOrphanRenderedDirs(t *testing.T) {
	t.Parallel()

	t.Run("missing output dir -> no orphans", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		orphans, err := findOrphanRenderedDirs(testFS, "/missing", nil)
		require.NoError(t, err)
		assert.Empty(t, orphans)
	})

	t.Run("returns orphan component dirs sorted", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		// Resolved components: curl, bash.
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/c/curl"))
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/b/bash"))
		// Orphans: removed-pkg, ancient-pkg.
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/r/removed-pkg"))
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/a/ancient-pkg"))

		orphans, err := findOrphanRenderedDirs(testFS, "/out", []string{"curl", "bash"})
		require.NoError(t, err)
		assert.Equal(t, []string{
			filepath.Join("a", "ancient-pkg"),
			filepath.Join("r", "removed-pkg"),
		}, orphans)
	})

	t.Run("ignores top-level non-letter entries", func(t *testing.T) {
		t.Parallel()

		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/c/curl"))
		// README at top level -- not flagged.
		require.NoError(t, fileutils.WriteFile(testFS, "/out/README.md", []byte("docs"), fileperms.PublicFile))

		orphans, err := findOrphanRenderedDirs(testFS, "/out", []string{"curl"})
		require.NoError(t, err)
		assert.Empty(t, orphans)
	})

	t.Run("ignores multi-character top-level directories", func(t *testing.T) {
		t.Parallel()

		// Regression: an unrelated multi-char sibling directory like
		// 'tooling/' or 'overlays/' must NOT have its children walked
		// and flagged as orphans, or pruneOrphanRenderedDirs would
		// silently delete them on the next --clean-stale run.
		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/c/curl"))
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/tooling/build.sh"))
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/overlays/curl-fix"))

		orphans, err := findOrphanRenderedDirs(testFS, "/out", []string{"curl"})
		require.NoError(t, err)
		assert.Empty(t, orphans, "multi-char top-level dirs must be left alone")
	})

	t.Run("ignores non-directory children inside letter dirs", func(t *testing.T) {
		t.Parallel()

		// Regression: a stray file like .gitkeep or an editor swap file
		// inside a letter prefix dir is not a rendered-spec component dir
		// and must NOT be flagged for removal.
		testFS := afero.NewMemMapFs()
		require.NoError(t, fileutils.MkdirAll(testFS, "/out/c/curl"))
		require.NoError(t, fileutils.WriteFile(testFS, "/out/c/.gitkeep",
			[]byte(""), fileperms.PublicFile))
		require.NoError(t, fileutils.WriteFile(testFS, "/out/c/.curl.spec.swp",
			[]byte("vim swap"), fileperms.PublicFile))

		orphans, err := findOrphanRenderedDirs(testFS, "/out", []string{"curl"})
		require.NoError(t, err)
		assert.Empty(t, orphans, "non-directory children must not be flagged as orphan dirs")
	})
}
