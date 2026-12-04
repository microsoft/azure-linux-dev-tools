// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sources

import (
	"bytes"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/spec"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyOverlayListPatchNumberWarnings(t *testing.T) {
	tests := []struct {
		name         string
		existing     int
		additions    int
		replacement  string
		editor       spec.EditorMode
		patchlist    bool
		failOverlay  bool
		replaceFirst bool
		archiveFirst bool
		wantNumbers  []int
	}{
		{
			name: "matching selection", existing: 2, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2",
		},
		{
			name: "upstream added a patch", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2", wantNumbers: []int{3},
		},
		{
			name: "multiple matching additions", existing: 2, additions: 2,
			replacement: "%autopatch -p1 -m 2 -M 2\n%autopatch -p1 -m 3 -M 3",
		},
		{
			name: "multiple additions shifted", existing: 3, additions: 2,
			replacement: "%autopatch -p1 -m 2 -M 2\n%autopatch -p1 -m 3 -M 3", wantNumbers: []int{4},
		},
		{
			name: "all selections stale", existing: 4, additions: 2,
			replacement: "%autopatch -p1 -m 2 -M 2\n%autopatch -p1 -m 3 -M 3", wantNumbers: []int{4, 5},
		},
		{
			name: "patch-add alone uses autosetup", existing: 2, additions: 1,
		},
		{
			name: "unrelated replacement", existing: 2, additions: 1,
			replacement: "%autosetup -p1",
		},
		{
			name: "range is not a singleton", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 0 -M 2",
		},
		{
			name: "commented command", existing: 3, additions: 1,
			replacement: "# %autopatch -p1 -m 2 -M 2",
		},
		{
			name: "macro selection", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m %{patch_number} -M %{patch_number}",
		},
		{
			name: "different strip level", existing: 3, additions: 1,
			replacement: "%autopatch -p0 -m 2 -M 2",
		},
		{
			name: "whitespace and leading zeros", existing: 2, additions: 1,
			replacement: "\t%autopatch\t-p1  -m 002\t-M 02 \r",
		},
		{
			name: "patch zero", additions: 1,
			replacement: "%autopatch -p1 -m 0 -M 00",
		},
		{
			name: "replacement precedes patch-add", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2", replaceFirst: true, wantNumbers: []int{3},
		},
		{
			name: "archive overlays do not stop the check", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2", archiveFirst: true, wantNumbers: []int{3},
		},
		{
			name: "failed later overlay suppresses warning", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2", failOverlay: true,
		},
		{
			name: "legacy assigned number unavailable", existing: 3, additions: 1,
			replacement: "%autopatch -p1 -m 2 -M 2", editor: spec.EditorLegacy,
		},
		{
			name: "patchlist assigned number unavailable", additions: 1, patchlist: true,
			replacement: "%autopatch -p1 -m 2 -M 2",
		},
		{
			name: "application overlay without patch-add", existing: 3,
			replacement: "%autopatch -p1 -m 2 -M 2",
		},
	}

	for _, withoutLockfile := range []bool{false, true} {
		for _, testCase := range tests {
			t.Run(fmt.Sprintf("lockless=%t/%s", withoutLockfile, testCase.name), func(t *testing.T) {
				ctx := testctx.NewCtx()
				fs := ctx.FS()
				require.NoError(t, fs.MkdirAll("/sources", fileperms.PublicDir))
				require.NoError(t, fs.MkdirAll("/patches", fileperms.PublicDir))

				lines := []string{"Name: example", "Version: 1", "Release: 1"}
				for number := range testCase.existing {
					lines = append(lines, fmt.Sprintf("Patch%d: upstream-%d.patch", number, number))
				}

				if testCase.patchlist {
					lines = append(lines, "%patchlist", "upstream.patch")
				}

				lines = append(lines, "%prep", "%autosetup", "%build")
				specPath := "/sources/example.spec"
				require.NoError(t, fileutils.WriteFile(fs, specPath, []byte(strings.Join(lines, "\n")+"\n"),
					fileperms.PublicFile))

				var overlays []projectconfig.ComponentOverlay

				if testCase.archiveFirst {
					overlays = append(overlays, projectconfig.ComponentOverlay{
						Type: projectconfig.ComponentOverlayRemoveFile, Archive: "upstream.tar.gz", Filename: "unused",
					})
				}

				for number := range testCase.additions {
					source := fmt.Sprintf("/patches/fix-%d.patch", number)
					require.NoError(t, fileutils.WriteFile(fs, source, []byte("patch content\n"), fileperms.PublicFile))
					overlays = append(overlays, projectconfig.ComponentOverlay{
						Type: projectconfig.ComponentOverlayAddPatch, Source: source,
						Filename: fmt.Sprintf("cve-%d.patch", number),
					})
				}

				if testCase.replacement != "" {
					replacement := projectconfig.ComponentOverlay{
						Type:        projectconfig.ComponentOverlaySearchAndReplaceInSpec,
						SectionName: "%prep", Regex: "^%autosetup$",
						Replacement: "%autosetup -N\n%autopatch -M 1\n" + testCase.replacement,
					}
					if testCase.replaceFirst {
						overlays = append([]projectconfig.ComponentOverlay{replacement}, overlays...)
					} else {
						overlays = append(overlays, replacement)
					}
				}

				if testCase.failOverlay {
					overlays = append(overlays, projectconfig.ComponentOverlay{
						Type:        projectconfig.ComponentOverlaySearchAndReplaceInSpec,
						SectionName: "%prep", Regex: "^missing command$", Replacement: "unused",
					})
				}

				var logs bytes.Buffer

				originalLogger := slog.Default()
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
				t.Cleanup(func() { slog.SetDefault(originalLogger) })

				editor := testCase.editor
				if editor == "" {
					editor = spec.EditorStructural
				}

				preparer := &sourcePreparerImpl{
					fs: fs, dryRunnable: ctx, specEditor: editor, withoutLockfile: withoutLockfile,
				}

				err := preparer.applyOverlayList("example", overlays, filepath.Dir(specPath), specPath)
				if testCase.failOverlay {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}

				if len(testCase.wantNumbers) == 0 {
					assert.Empty(t, logs.String())
				} else {
					assert.Equal(t, len(testCase.wantNumbers), strings.Count(logs.String(), "level=WARN"))
					assert.Contains(t, logs.String(), "component=example")
					assert.Contains(t, logs.String(), "file=cve-")
					assert.Contains(t, logs.String(), "Patch application overlay may be stale")

					for _, number := range testCase.wantNumbers {
						assert.Contains(t, logs.String(), fmt.Sprintf("assigned_number=%d", number))
					}
				}
			})
		}
	}
}

func TestIsGitInternalPath(t *testing.T) {
	tests := []struct {
		path     string
		expected bool
	}{
		// Root-level .git directory contents.
		{".git/HEAD", true},
		{".git/config", true},
		{".git/objects/pack/pack-abc.idx", true},

		// Pseudo-absolute root-level .git paths (/prefix from BasePathFs).
		{"/.git/HEAD", true},
		{"/.git/objects/pack/pack-abc.idx", true},

		// Nested .git directories (e.g., submodules).
		{"subdir/.git/HEAD", true},
		{"vendor/lib/.git/objects/pack-abc.idx", true},

		// Non-.git paths that should NOT match.
		{".gitignore", false},
		{".gitattributes", false},
		{"foo.spec", false},
		{"src/main.go", false},
		{"git/config", false},
		{"my.gitconfig", false},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			assert.Equal(t, tt.expected, isGitInternalPath(tt.path))
		})
	}
}
