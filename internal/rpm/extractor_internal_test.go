// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package rpm

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/cavaliergopher/cpio"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestExtractor(t *testing.T) (*RPMExtractorImpl, string, string) {
	t.Helper()

	tmpDir := t.TempDir()
	destDir := filepath.Join(tmpDir, "dest")
	require.NoError(t, os.MkdirAll(destDir, 0o755))

	return &RPMExtractorImpl{}, destDir, tmpDir
}

func writeCpioSymlink(t *testing.T, writer *cpio.Writer, name, linkname string) {
	t.Helper()

	require.NoError(t, writer.WriteHeader(&cpio.Header{
		Name:     name,
		Mode:     cpio.TypeSymlink | 0o777,
		Linkname: linkname,
		Size:     int64(len(linkname)),
	}))
	_, err := writer.Write([]byte(linkname))
	require.NoError(t, err)
}

func writeCpioRegularFile(t *testing.T, writer *cpio.Writer, name string, data []byte) {
	t.Helper()

	require.NoError(t, writer.WriteHeader(&cpio.Header{
		Name: name,
		Mode: cpio.TypeReg | 0o644,
		Size: int64(len(data)),
	}))
	_, err := writer.Write(data)
	require.NoError(t, err)
}

func TestExtractArchiveContentsRejectsTraversal(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioRegularFile(t, writer, "../escaped.txt", []byte("owned"))
	require.NoError(t, writer.Close())

	extractor, destDir, tmpDir := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	escaped := filepath.Join(tmpDir, "escaped.txt")
	_, statErr := os.Stat(escaped)
	assert.True(t, os.IsNotExist(statErr), "the traversing entry must not be written outside the destination")
}

func TestExtractArchiveContentsRejectsSymlinkTraversal(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "escape", "../outside")
	require.NoError(t, writer.Close())

	extractor, destDir, tmpDir := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	escaped := filepath.Join(tmpDir, "outside")
	_, statErr := os.Stat(escaped)
	assert.True(t, os.IsNotExist(statErr), "symlink target must not escape the destination")
}

func TestExtractArchiveContentsRejectsAbsoluteSymlink(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "escape", "/etc/passwd")
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)
}

func TestExtractArchiveContentsAcceptsValidSymlink(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "usr/bin/link", "../bin/target")
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.NoError(t, err)

	linkPath := filepath.Join(destDir, "usr/bin/link")
	target, err := os.Readlink(linkPath)
	require.NoError(t, err)
	assert.Equal(t, "../bin/target", target)
}

func TestExtractArchiveContentsAcceptsValidFile(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioRegularFile(t, writer, "usr/bin/tool", []byte("hello world"))
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.NoError(t, err)

	filePath := filepath.Join(destDir, "usr/bin/tool")
	content, err := os.ReadFile(filePath)
	require.NoError(t, err)
	assert.Equal(t, []byte("hello world"), content)
}

func TestExtractArchiveContentsRejectsSymlinkChain(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "a", ".")
	writeCpioSymlink(t, writer, "b", "a/..")
	writeCpioRegularFile(t, writer, "b/escaped.txt", []byte("owned"))
	require.NoError(t, writer.Close())

	extractor, destDir, tmpDir := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	escaped := filepath.Join(tmpDir, "escaped.txt")
	_, statErr := os.Stat(escaped)
	assert.True(t, os.IsNotExist(statErr), "the symlink chain must not write outside the destination")
}

func TestExtractArchiveContentsRejectsRootedEntryName(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioRegularFile(t, writer, "/escaped.txt", []byte("owned"))
	require.NoError(t, writer.Close())

	extractor, destDir, tmpDir := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	escaped := filepath.Join(tmpDir, "escaped.txt")
	_, statErr := os.Stat(escaped)
	assert.True(t, os.IsNotExist(statErr), "the rooted entry name must not be written outside the destination")
}

func TestExtractArchiveContentsAcceptsDirectoryEntry(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	require.NoError(t, writer.WriteHeader(&cpio.Header{
		Name: "usr/share/doc",
		Mode: cpio.TypeDir | 0o755,
	}))
	writeCpioRegularFile(t, writer, "usr/share/doc/README", []byte("docs"))
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	require.NoError(t, extractor.extractArchiveContents(&payload, destDir))

	info, err := os.Stat(filepath.Join(destDir, "usr", "share", "doc"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())

	content, err := os.ReadFile(filepath.Join(destDir, "usr", "share", "doc", "README"))
	require.NoError(t, err)
	assert.Equal(t, "docs", string(content))
}

func TestExtractArchiveContentsRejectsSymlinkThroughAliasedParent(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "alias", ".")
	writeCpioSymlink(t, writer, "alias/link", "../outside")
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	_, statErr := os.Lstat(filepath.Join(destDir, "link"))
	assert.True(t, os.IsNotExist(statErr), "the escaping symlink must be removed")
}

func TestExtractArchiveContentsRejectsSymlinkChainCompletedLater(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "up", "hop/..")
	writeCpioSymlink(t, writer, "hop", ".")
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	_, statErr := os.Lstat(filepath.Join(destDir, "up"))
	assert.True(t, os.IsNotExist(statErr), "the escaping symlink must be removed")
}

func TestExtractArchiveContentsAcceptsSymlinkChainWithinDestination(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioRegularFile(t, writer, "usr/lib/libfoo.so.1.0", []byte("lib"))
	writeCpioSymlink(t, writer, "usr/lib/libfoo.so.1", "libfoo.so.1.0")
	writeCpioSymlink(t, writer, "usr/lib/libfoo.so", "libfoo.so.1")
	writeCpioSymlink(t, writer, "lib", "usr/lib")
	writeCpioSymlink(t, writer, "usr/bin/dangling", "../missing/target")
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	require.NoError(t, extractor.extractArchiveContents(&payload, destDir))

	content, err := os.ReadFile(filepath.Join(destDir, "lib", "libfoo.so"))
	require.NoError(t, err)
	assert.Equal(t, "lib", string(content))
}

func TestExtractArchiveContentsRemovesEscapingSymlinksOnLaterFailure(t *testing.T) {
	var payload bytes.Buffer

	writer := cpio.NewWriter(&payload)
	writeCpioSymlink(t, writer, "alias", ".")
	writeCpioSymlink(t, writer, "alias/first", "../outside")
	writeCpioSymlink(t, writer, "alias/second", "../elsewhere")
	writeCpioRegularFile(t, writer, "../escaped.txt", []byte("owned"))
	require.NoError(t, writer.Close())

	extractor, destDir, _ := newTestExtractor(t)

	err := extractor.extractArchiveContents(&payload, destDir)
	require.Error(t, err)

	for _, name := range []string{"first", "second"} {
		_, statErr := os.Lstat(filepath.Join(destDir, name))
		assert.True(t, os.IsNotExist(statErr), "escaping symlink %q must be removed", name)
	}
}
