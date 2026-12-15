// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package rpm_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/rpm"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	packagePath = "/mft_kernel-4.30.0-11.azl3.src.rpm"
	txtFilePath = "/test.txt"
)

// Global in-memory filesystem storing the test files pre-cached
// in the initialization phase.
// This avoids the need for network access during tests.
//
//nolint:gochecknoglobals
var cacheFS = afero.NewMemMapFs()

func TestMain(m *testing.M) {
	err := setUpTestFiles()
	if err != nil {
		panic("Failed to set up test server: " + err.Error())
	}

	os.Exit(m.Run())
}

func setUpTestFiles() error {
	err := setUpRPMFile()
	if err != nil {
		return err
	}

	return setUpNonRPMFile()
}

func setUpNonRPMFile() error {
	data := []byte("This is a test file that is not an RPM.")

	return fileutils.WriteFile(cacheFS, txtFilePath, data, fileperms.PublicFile)
}

func setUpRPMFile() error {
	pmcPackageURL := "https://packages.microsoft.com/azurelinux/3.0/prod/base/srpms/Packages/m" + packagePath

	request, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodGet,
		pmcPackageURL,
		nil)
	if err != nil {
		return err
	}

	pmcRPM, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}

	defer pmcRPM.Body.Close()

	data, err := io.ReadAll(pmcRPM.Body)
	if err != nil {
		return err
	}

	err = fileutils.WriteFile(cacheFS, packagePath, data, fileperms.PublicFile)
	if err != nil {
		return err
	}

	return nil
}

func getFileStream(t *testing.T, filePath string) io.ReadCloser {
	t.Helper()

	file, err := cacheFS.Open(filePath)
	require.NoError(t, err)

	return file
}

func TestNewRPMExtractor(t *testing.T) {
	t.Run("valid filesystem succeeds", func(t *testing.T) {
		extractor, err := rpm.NewRPMExtractorImpl(afero.NewMemMapFs())
		require.NoError(t, err)

		assert.NotNil(t, extractor)
	})

	t.Run("nil filesystem fails", func(t *testing.T) {
		extractor, err := rpm.NewRPMExtractorImpl(nil)
		require.Error(t, err)

		assert.Nil(t, extractor)
	})
}

func TestExtractSucceedsForValidRPM(t *testing.T) {
	expectedFiles := []string{
		"kernel-mft-4.30.0.tgz",
		"mft_kernel.spec",
	}

	testRPMStream := getFileStream(t, packagePath)
	defer testRPMStream.Close()

	tmpDir := t.TempDir()
	destDir := filepath.Join(tmpDir, "output")

	localFS := afero.NewOsFs()
	extractor, err := rpm.NewRPMExtractorImpl(localFS)
	require.NoError(t, err)
	require.NotNil(t, extractor)

	err = extractor.Extract(testRPMStream, destDir)
	require.NoError(t, err)

	entries, err := afero.ReadDir(localFS, destDir)
	require.NoError(t, err)
	assert.Len(t, entries, len(expectedFiles))

	for _, file := range entries {
		assert.Contains(t, expectedFiles, file.Name())
	}
}

func TestExtractFailsForNonRPMFile(t *testing.T) {
	testTxtStream := getFileStream(t, txtFilePath)
	defer testTxtStream.Close()

	tmpDir := t.TempDir()
	destDir := filepath.Join(tmpDir, "output")

	localFS := afero.NewOsFs()
	extractor, err := rpm.NewRPMExtractorImpl(localFS)
	require.NoError(t, err)
	require.NotNil(t, extractor)

	err = extractor.Extract(testTxtStream, destDir)
	require.Error(t, err)

	exists, err := afero.DirExists(localFS, destDir)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestExtractFailureSimulation(t *testing.T) {
	tmpDir := t.TempDir()
	destDir := filepath.Join(tmpDir, "output")

	localFS := afero.NewOsFs()
	extractor, err := rpm.NewRPMExtractorImpl(localFS)
	require.NoError(t, err)
	require.NotNil(t, extractor)

	t.Run("nil stream should fail", func(t *testing.T) {
		err := extractor.Extract(nil, destDir)
		assert.Error(t, err)
	})

	t.Run("empty destination path should fail", func(t *testing.T) {
		testRPMStream := getFileStream(t, packagePath)
		defer testRPMStream.Close()

		err := extractor.Extract(testRPMStream, "")
		assert.Error(t, err)
	})
}

func TestExtractCorruptedData(t *testing.T) {
	tmpDir := t.TempDir()
	destDir := filepath.Join(tmpDir, "output")

	t.Run("truncated header fails gracefully", func(t *testing.T) {
		localFS := afero.NewOsFs()

		extractor, err := rpm.NewRPMExtractorImpl(localFS)
		require.NoError(t, err)

		corruptData := strings.NewReader("\xed\xab\xee\xdb\x03\x00")

		err = extractor.Extract(io.NopCloser(corruptData), destDir)
		require.Error(t, err)
	})

	t.Run("random bytes fail gracefully", func(t *testing.T) {
		localFS := afero.NewOsFs()

		extractor, err := rpm.NewRPMExtractorImpl(localFS)
		require.NoError(t, err)

		randomData := strings.NewReader("this is definitely not an RPM file with random garbage content")

		err = extractor.Extract(io.NopCloser(randomData), destDir)
		require.Error(t, err)
	})

	t.Run("empty stream fails gracefully", func(t *testing.T) {
		localFS := afero.NewOsFs()

		extractor, err := rpm.NewRPMExtractorImpl(localFS)
		require.NoError(t, err)

		emptyData := strings.NewReader("")

		err = extractor.Extract(io.NopCloser(emptyData), destDir)
		require.Error(t, err)
	})
}
