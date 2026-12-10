// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package rpm

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cavaliergopher/cpio"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestContainedPath(t *testing.T) {
	testCases := map[string]struct {
		name      string
		wantError bool
	}{
		"plain file":         {name: "usr/bin/tool", wantError: false},
		"current dir":        {name: "./file", wantError: false},
		"parent traversal":   {name: "../escaped.txt", wantError: true},
		"deep traversal":     {name: "../../../etc/profile", wantError: true},
		"embedded traversal": {name: "usr/../../escaped", wantError: true},
		"rooted traversal":   {name: "/../escaped", wantError: true},
	}

	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			got, err := containedPath("/dest", testCase.name)
			if testCase.wantError {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
			assert.True(t, got == "/dest" || strings.HasPrefix(got, "/dest/"),
				"contained path %#q must stay under the destination", got)
		})
	}
}

func TestValidateSymlinkTarget(t *testing.T) {
	testCases := map[string]struct {
		name      string
		linkname  string
		wantError bool
	}{
		"local sibling":      {name: "a/link", linkname: "target", wantError: false},
		"local subdir":       {name: "a/link", linkname: "../a/target", wantError: false},
		"absolute target":    {name: "a/link", linkname: "/etc/passwd", wantError: true},
		"escaping target":    {name: "a/link", linkname: "../../outside", wantError: true},
		"escaping from root": {name: "link", linkname: "../outside", wantError: true},
	}

	for name, testCase := range testCases {
		t.Run(name, func(t *testing.T) {
			err := validateSymlinkTarget(testCase.name, testCase.linkname)
			if testCase.wantError {
				require.Error(t, err)

				return
			}

			require.NoError(t, err)
		})
	}
}

func TestExtractArchiveContentsRejectsTraversal(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	data := []byte("owned")
	require.NoError(t, writer.WriteHeader(&cpio.Header{
		Name: "../escaped.txt",
		Mode: cpio.TypeReg | 0o644,
		Size: int64(len(data)),
	}))
	_, err := writer.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	memFS := afero.NewMemMapFs()
	require.NoError(t, memFS.MkdirAll("/work/dest", 0o755))

	linker, _ := interface{}(memFS).(afero.Linker)
	extractor := &RPMExtractorImpl{fs: memFS, fsLinker: linker}

	err = extractor.extractArchiveContents(&payload, "/work/dest")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "escapes destination")

	escaped, statErr := afero.Exists(memFS, "/work/escaped.txt")
	require.NoError(t, statErr)
	assert.False(t, escaped, "the traversing entry must not be written outside the destination")
}
