// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

//go:generate go tool -modfile=../../tools/mockgen/go.mod mockgen -source=extractor.go -destination=rpm_test/extractor_mocks.go -package=rpm_test --copyright_file=../../.license-preamble

package rpm

import (
	"compress/bzip2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/cavaliergopher/cpio"
	rpmlib "github.com/cavaliergopher/rpm"
	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/defers"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

const maxSymlinkHops = 255

var errSymlinkEscapes = errors.New("symlink resolves outside the destination")

// RPMExtractor interface defines methods for extracting RPM packages.
type RPMExtractor interface {
	// Extract extracts the contents of an RPM to the specified destination directory
	Extract(rpmStream io.Reader, destDir string) error
}

// RPMExtractorImpl implements [RPMExtractor].
type RPMExtractorImpl struct{}

// Ensure RPMExtractorImpl implements [RPMExtractor].
var _ RPMExtractor = (*RPMExtractorImpl)(nil)

// NewRPMExtractorImpl creates a new RPMExtractor instance.
func NewRPMExtractorImpl() RPMExtractor {
	return &RPMExtractorImpl{}
}

// Extract extracts the contents of an RPM file to the specified destination directory
// If destDir is empty, it will extract to the current directory.
func (e *RPMExtractorImpl) Extract(rpmStream io.Reader, destinationPath string) (err error) {
	if destinationPath == "" {
		return errors.New("destination path cannot be empty")
	}

	if rpmStream == nil {
		return errors.New("RPM file stream cannot be nil")
	}

	slog.Debug("Extracting RPM file",
		"destination", destinationPath,
	)

	// Get package information from the RPM.
	// When [rpmlib.Read] is done, the stream is at the beginning of the payload,
	// thus we can pass it directly to [getDecompressor].
	pkg, err := rpmlib.Read(rpmStream)
	if err != nil {
		return fmt.Errorf("failed to read RPM headers:\n%w", err)
	}

	payloadFormat := pkg.PayloadFormat()
	if payloadFormat != "cpio" {
		return fmt.Errorf("unsupported payload format %#q", payloadFormat)
	}

	payloadReader, err := getDecompressor(pkg.PayloadCompression(), rpmStream)
	if err != nil {
		return fmt.Errorf("failed to create decompression reader:\n%w", err)
	}
	defer defers.HandleDeferError(payloadReader.Close, &err)

	err = e.extractArchiveContents(payloadReader, destinationPath)
	if err != nil {
		return fmt.Errorf("failed to extract RPM contents:\n%w", err)
	}

	return nil
}

func (e *RPMExtractorImpl) extractArchiveContents(payloadReader io.Reader, destinationPath string) (err error) {
	if err := os.MkdirAll(destinationPath, fileperms.PublicDir); err != nil {
		return fmt.Errorf("creating destination %#q:\n%w", destinationPath, err)
	}

	root, err := os.OpenRoot(destinationPath)
	if err != nil {
		return fmt.Errorf("opening destination root %#q:\n%w", destinationPath, err)
	}
	defer defers.HandleDeferError(root.Close, &err)

	cpioReader := cpio.NewReader(payloadReader)

	var symlinks []string

	defer func() {
		err = errors.Join(err, validateSymlinks(root, symlinks))
	}()

	for {
		hdr, readErr := cpioReader.Next()
		if errors.Is(readErr, io.EOF) {
			break
		}

		if readErr != nil {
			return fmt.Errorf("failed reading cpio header:\n%w", readErr)
		}

		if !e.isSupportedFileType(hdr) {
			slog.Warn("Skipping unsupported file type in RPM",
				"file", hdr.Name)

			continue
		}

		slog.Debug("Extracting file from RPM",
			"file", hdr.Name,
			"size", hdr.Size,
			"mode", hdr.FileInfo().Mode())

		name := filepath.Clean(hdr.Name)
		if name == "." {
			continue
		}

		if hdr.Mode.IsDir() {
			err = e.extractDirectory(root, name, hdr.FileInfo().Mode().Perm())
		} else {
			err = e.extractNonDir(root, hdr, name, cpioReader)
		}

		if err != nil {
			return fmt.Errorf("failed to extract %#q from RPM:\n%w", hdr.Name, err)
		}

		if hdr.FileInfo().Mode()&os.ModeSymlink != 0 {
			symlinks = append(symlinks, name)
		}
	}

	return nil
}

func validateSymlinks(root *os.Root, symlinks []string) error {
	errs := make([]error, 0, len(symlinks))

	for _, link := range symlinks {
		resolveErr := resolveWithinRoot(root, link)
		if resolveErr == nil {
			continue
		}

		errs = append(errs, fmt.Errorf("cpio symlink %#q does not stay within the destination:\n%w", link, resolveErr))

		if removeErr := root.Remove(link); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("failed to remove escaping symlink %#q:\n%w", link, removeErr))
		}
	}

	return errors.Join(errs...)
}

func resolveWithinRoot(root *os.Root, name string) error {
	pending := strings.Split(filepath.ToSlash(name), "/")
	resolved := make([]string, 0, len(pending))

	for hops := 0; len(pending) > 0; {
		component := pending[0]
		pending = pending[1:]

		switch component {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return errSymlinkEscapes
			}

			resolved = resolved[:len(resolved)-1]

			continue
		}

		current := filepath.Join(append(slices.Clone(resolved), component)...)

		target, isLink, err := readLinkWithinRoot(root, current)
		if err != nil {
			return err
		}

		if !isLink {
			resolved = append(resolved, component)

			continue
		}

		hops++
		if hops > maxSymlinkHops {
			return fmt.Errorf("too many levels of symlinks resolving %#q", name)
		}

		if filepath.IsAbs(target) {
			return errSymlinkEscapes
		}

		pending = append(strings.Split(filepath.ToSlash(target), "/"), pending...)
	}

	return nil
}

func readLinkWithinRoot(root *os.Root, name string) (string, bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return "", false, nil
	}

	if err != nil {
		return "", false, fmt.Errorf("failed to inspect %#q:\n%w", name, err)
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return "", false, nil
	}

	target, err := root.Readlink(name)
	if err != nil {
		return "", false, fmt.Errorf("failed to read symlink %#q:\n%w", name, err)
	}

	return target, true, nil
}

func (e *RPMExtractorImpl) extractDirectory(root *os.Root, name string, mode os.FileMode) error {
	if err := root.MkdirAll(name, mode); err != nil {
		return fmt.Errorf("failed to create directory %#q:\n%w", name, err)
	}

	return nil
}

func (e *RPMExtractorImpl) extractNonDir(root *os.Root, hdr *cpio.Header, name string, cpioReader *cpio.Reader) error {
	dirName := filepath.Dir(name)
	if dirName != "." {
		if err := root.MkdirAll(dirName, fileperms.PublicDir); err != nil {
			return fmt.Errorf("failed to create target file directory %#q:\n%w", dirName, err)
		}
	}

	if hdr.Mode.IsRegular() {
		return e.extractRegularFile(root, hdr, name, cpioReader)
	}

	if filepath.IsAbs(hdr.Linkname) {
		return fmt.Errorf("cpio symlink %#q has absolute target %#q", name, hdr.Linkname)
	}

	resolved := filepath.Clean(filepath.Join(filepath.Dir(name), hdr.Linkname))
	if !filepath.IsLocal(resolved) {
		return fmt.Errorf("cpio symlink %#q resolves to non-local path %#q (target %#q)", name, resolved, hdr.Linkname)
	}

	if err := root.Symlink(hdr.Linkname, name); err != nil {
		return fmt.Errorf("failed to create symlink %#q for %#q:\n%w", hdr.Linkname, name, err)
	}

	return nil
}

func (e *RPMExtractorImpl) extractRegularFile(
	root *os.Root, hdr *cpio.Header, name string, cpioReader *cpio.Reader,
) (err error) {
	mode := hdr.FileInfo().Mode()

	outFile, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("failed to create file %#q:\n%w", name, err)
	}
	defer defers.HandleDeferError(outFile.Close, &err)

	if _, err := io.Copy(outFile, cpioReader); err != nil {
		return fmt.Errorf("failed to write file %#q:\n%w", name, err)
	}

	return nil
}

func getDecompressor(compression string, fileReader io.Reader) (io.ReadCloser, error) {
	switch compression {
	case "bzip2", "bz2":
		return io.NopCloser(bzip2.NewReader(fileReader)), nil
	case "gzip", "gz":
		gzipReader, err := gzip.NewReader(fileReader)
		if err != nil {
			return nil, fmt.Errorf("failed to create gzip reader:\n%w", err)
		}

		return gzipReader, nil
	case "lzma":
		lzmaReader, err := lzma.NewReader(fileReader)
		if err != nil {
			return nil, fmt.Errorf("failed to create lzma reader:\n%w", err)
		}

		return io.NopCloser(lzmaReader), nil
	case "xz":
		xzReader, err := xz.NewReader(fileReader)
		if err != nil {
			return nil, fmt.Errorf("failed to create xz reader:\n%w", err)
		}

		return io.NopCloser(xzReader), nil
	case "zstd":
		zstdReader, err := zstd.NewReader(fileReader)
		if err != nil {
			return nil, fmt.Errorf("failed to create zstd reader:\n%w", err)
		}

		return zstdReader.IOReadCloser(), nil
	}

	return nil, fmt.Errorf("unsupported compression %#q", compression)
}

// isSupportedFileType checks if the file type is supported for extraction.
// Currently we support regular files, directories, and symbolic links.
func (e *RPMExtractorImpl) isSupportedFileType(hdr *cpio.Header) bool {
	return hdr.Mode.IsRegular() ||
		hdr.Mode.IsDir() ||
		hdr.FileInfo().Mode()&os.ModeSymlink != 0
}
