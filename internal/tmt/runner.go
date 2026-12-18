// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package tmt

import (
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/afero"
)

const (
	tmtJUnitPhase    = "azldev-junit"
	tmtPipeWaitDelay = 2 * time.Second
	tmtTearDownDelay = 30 * time.Second
	tmtHostRunRoot   = "/var/tmp"
	tmtHostRunPrefix = "azldev-tmt-"
	tmtRunTempDir    = "tmp"
	tmtHostSentinel  = ".azldev-tmt-host"
)

var tmtHostRunDirPattern = regexp.MustCompile(
	`^` + regexp.QuoteMeta(tmtHostRunRoot) + `/` + regexp.QuoteMeta(tmtHostRunPrefix) + `[0-9]+$`,
)

func executeComponentTMTTests(
	env *azldev.Env, workDir string, tests []projectconfig.ResolvedTest, settings tmtRunSettings,
) ([]azldev.TestRunResult, error) {
	workDir, err := componentTMTWorkDir(env, workDir)
	if err != nil {
		return nil, err
	}

	root := filepath.Join(workDir, "<dry-run>")
	if !env.DryRun() {
		if err := env.FS().MkdirAll(workDir, fileperms.PrivateDir); err != nil {
			return nil, fmt.Errorf("create TMT work directory:\n%w", err)
		}

		root, err = fileutils.MkdirTemp(env.FS(), workDir, "azldev-test-")
		if err != nil {
			return nil, fmt.Errorf("create test artifact directory:\n%w", err)
		}

		slog.Info("Retaining test artifacts", "path", root)
		settings.SetupLog = filepath.Join(root, "setup.log")
	}

	results := make([]azldev.TestRunResult, 0, len(tests))
	for index, test := range tests {
		result := azldev.TestRunResult{Test: test.Name, JUnit: []string{}}
		if !env.DryRun() {
			result.ArtifactDir = root
		}

		results = append(results, result)

		if index == 0 {
			_, settings.TMTProgramPath, err = prepareTMTEnvironment(
				env, workDir, settings.Provision, settings.SourceDir != "", settings.SetupLog,
			)
			if err != nil {
				return results, err
			}
		}

		settings.WorkDir = filepath.Join(root, fmt.Sprintf("%03d-%s", index+1, test.Name))

		runErr := runOneTMTTest(env, test, settings, &results[index])
		if !env.DryRun() {
			results[index].JUnit = collectTMTJUnit(env.FS(), root, filepath.Join(settings.WorkDir, "native"))
		}

		if runErr != nil {
			return results, fmt.Errorf("TMT test %#q:\n%w", test.Name, runErr)
		}
	}

	return results, nil
}

func prepareRemoteTMTRunDir(env *azldev.Env) (string, error) {
	if env.DryRun() {
		return filepath.Join(tmtHostRunRoot, tmtHostRunPrefix+"<dry-run>"), nil
	}

	if err := env.FS().MkdirAll(tmtHostRunRoot, fileperms.PublicDir); err != nil {
		return "", fmt.Errorf("create TMT host run root %#q:\n%w", tmtHostRunRoot, err)
	}

	runDir, err := fileutils.MkdirTemp(env.FS(), tmtHostRunRoot, tmtHostRunPrefix)
	if err != nil {
		return "", fmt.Errorf("create TMT host run directory:\n%w", err)
	}

	prepareErr := validateRemoteTMTRunDir(runDir)
	if prepareErr == nil {
		prepareErr = env.FS().Chmod(runDir, fileperms.PrivateDir)
	}

	if prepareErr == nil {
		prepareErr = env.FS().Mkdir(filepath.Join(runDir, tmtRunTempDir), fileperms.PrivateDir)
	}

	if prepareErr == nil {
		prepareErr = fileutils.WriteFile(
			env.FS(), filepath.Join(runDir, tmtHostSentinel), []byte("host\n"), fileperms.PrivateFile,
		)
	}

	if prepareErr != nil {
		return "", errors.Join(
			fmt.Errorf("prepare private TMT host run directory %#q:\n%w", runDir, prepareErr),
			env.FS().RemoveAll(runDir),
		)
	}

	return runDir, nil
}

func validateRemoteTMTRunDir(runDir string) error {
	if filepath.Clean(runDir) != runDir || !tmtHostRunDirPattern.MatchString(runDir) {
		return fmt.Errorf("invalid generated TMT run directory %#q", runDir)
	}

	return nil
}

func configureRemoteTMTCommand(
	command *exec.Cmd,
	signalProcessGroup func(int, syscall.Signal) error,
) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.WaitDelay = tmtTearDownDelay

	var (
		once      sync.Once
		signalErr error
	)

	command.Cancel = func() error {
		once.Do(func() {
			signalErr = signalProcessGroup(-command.Process.Pid, syscall.SIGTERM)
			if errors.Is(signalErr, syscall.ESRCH) {
				signalErr = os.ErrProcessDone
			}
		})

		return signalErr
	}
}

func finishRemoteTMTRun(env *azldev.Env, root string, settings tmtRunSettings) error {
	if env.DryRun() {
		return nil
	}

	source := filepath.Join(root, "native")
	destination := filepath.Join(settings.WorkDir, "native")

	err := copyTMTNativeArtifacts(env, source, destination)
	if err != nil {
		err = fmt.Errorf("copy TMT artifacts from %#q to %#q:\n%w", source, destination, err)
	}

	// A failed transfer leaves the only complete copy in the scratch directory.
	if err != nil || settings.KeepRunDir {
		slog.Info("Keeping TMT run directory", "path", root)
	} else if removeErr := removeTMTScratch(env.FS(), root); removeErr != nil {
		return fmt.Errorf("remove TMT run directory %#q:\n%w", root, removeErr)
	}

	return err
}

func removeTMTScratch(fs opctx.FS, root string) error {
	const ownerWriteSearch = 0o300

	if err := afero.Walk(fs, root, func(path string, info os.FileInfo, err error) error {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("inspect scratch path %#q:\n%w", path, err)
		}

		if info.IsDir() && info.Mode()&ownerWriteSearch != ownerWriteSearch {
			if err := fs.Chmod(path, info.Mode()|ownerWriteSearch); err != nil {
				return fmt.Errorf("make scratch directory %#q removable:\n%w", path, err)
			}
		}

		return nil
	}); err != nil {
		return fmt.Errorf("prepare scratch tree for removal:\n%w", err)
	}

	if err := fs.RemoveAll(root); err != nil {
		return fmt.Errorf("delete scratch tree:\n%w", err)
	}

	return nil
}

func copyTMTNativeArtifacts(env *azldev.Env, source string, destination string) error {
	info, err := lstatIfPossible(env.FS(), source)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("inspect source %#q:\n%w", source, err)
	}

	return copyTMTNativePath(env, source, destination, info)
}

func copyTMTNativePath(env *azldev.Env, source string, destination string, info os.FileInfo) error {
	mode := info.Mode()
	switch {
	case mode.IsDir():
		if err := env.FS().MkdirAll(destination, fileperms.PrivateDir); err != nil {
			return fmt.Errorf("create directory %#q:\n%w", destination, err)
		}

		dir, err := env.FS().Open(source)
		if err != nil {
			return fmt.Errorf("open directory %#q:\n%w", source, err)
		}

		entries, readErr := dir.Readdir(-1)

		closeErr := dir.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return fmt.Errorf("read directory %#q:\n%w", source, err)
		}

		for _, entry := range entries {
			childSource := filepath.Join(source, entry.Name())

			childInfo, err := lstatIfPossible(env.FS(), childSource)
			if err != nil {
				return fmt.Errorf("inspect path %#q:\n%w", childSource, err)
			}

			childDestination := filepath.Join(destination, entry.Name())
			if err := copyTMTNativePath(env, childSource, childDestination, childInfo); err != nil {
				return err
			}
		}

		if err := env.FS().Chmod(destination, mode.Perm()); err != nil {
			return fmt.Errorf("restore directory permissions for %#q:\n%w", destination, err)
		}

		return nil
	case mode.IsRegular():
		if err := fileutils.CopyFile(env, env.FS(), source, destination, fileutils.CopyFileOptions{
			PreserveFileMode: true,
		}); err != nil {
			return fmt.Errorf("copy file %#q to %#q:\n%w", source, destination, err)
		}

		return nil
	default:
		return nil
	}
}

func collectTMTJUnit(fs opctx.FS, root string, native string) []string {
	reports := []string{}

	info, err := lstatIfPossible(fs, native)
	if errors.Is(err, os.ErrNotExist) {
		return reports
	}

	if err != nil {
		slog.Warn("Unable to inspect TMT artifacts", "path", native, "error", err)

		return reports
	}

	if !info.IsDir() {
		slog.Warn("Skipping TMT artifacts: not a directory", "path", native)

		return reports
	}

	nativeFS := afero.NewIOFS(afero.NewBasePathFs(fs, native))

	err = iofs.WalkDir(nativeFS, ".", func(path string, entry iofs.DirEntry, err error) error {
		if err != nil {
			slog.Warn("Skipping unreadable TMT artifacts", "path", filepath.Join(native, path), "error", err)

			return nil
		}

		phaseDir := filepath.Dir(path)
		if entry.Name() == "junit.xml" && filepath.Base(phaseDir) == tmtJUnitPhase &&
			filepath.Base(filepath.Dir(phaseDir)) == "report" {
			rel, err := retainedTMTReport(fs, root, filepath.Join(native, path))
			if err != nil {
				slog.Warn("Skipping invalid TMT report", "path", filepath.Join(native, path), "error", err)
			} else {
				reports = append(reports, rel)
			}
		}

		return nil
	})
	if err != nil {
		slog.Warn("Unable to finish TMT report discovery", "path", native, "error", err)
	}

	return reports
}

func lstatIfPossible(fs opctx.FS, path string) (os.FileInfo, error) {
	if lstater, ok := fs.(afero.Lstater); ok {
		info, _, err := lstater.LstatIfPossible(path)

		return info, err //nolint:wrapcheck // The caller adds report context.
	}

	return fs.Stat(path) //nolint:wrapcheck // The caller adds report context.
}

func retainedTMTReport(fs opctx.FS, root string, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) || rel == "." {
		return "", fmt.Errorf("report %#q escapes artifact directory %#q", path, root)
	}

	current := root
	for _, part := range append([]string{"."}, strings.Split(rel, string(filepath.Separator))...) {
		current = filepath.Join(current, part)

		info, err := lstatIfPossible(fs, current)
		if err != nil {
			return "", fmt.Errorf("inspect report %#q:\n%w", current, err)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("report %#q contains a symlink", path)
		}

		if current == path && (!info.Mode().IsRegular() || info.Size() == 0) {
			return "", fmt.Errorf("report %#q is not a nonempty regular file", path)
		}
	}

	return filepath.ToSlash(rel), nil
}

// stdout and stderr may copy concurrently into the same transcript.
type testTranscript struct {
	mu     sync.Mutex
	writer io.Writer
	err    error
}

func (w *testTranscript) Write(data []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	count, err := w.writer.Write(data)
	if err == nil && count != len(data) {
		err = io.ErrShortWrite
	}

	w.err = errors.Join(w.err, err)

	return count, err
}

//nolint:wrapcheck // The deferred wrapper adds command/transcript context.
func runCapturedTMTCommand(
	env *azldev.Env, command *exec.Cmd, logPath string, captureOutput bool,
) (output string, exitCode *int, err error) {
	if env.DryRun() {
		slog.Info("Would run", "command", command.Args)

		return "", nil, nil
	}

	// Descendants may retain the pipes after cancellation kills their parent.
	// Remote TMT commands install a longer delay before this function is called.
	if command.WaitDelay == 0 {
		command.WaitDelay = tmtPipeWaitDelay
	}

	transcript := io.Discard

	if logPath != "" {
		file, openErr := env.FS().OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fileperms.PrivateFile)
		if openErr != nil {
			return "", nil, fmt.Errorf("open command transcript %#q:\n%w", logPath, openErr)
		}

		defer func() { err = errors.Join(err, file.Close()) }()

		transcript = file
	}

	log := &testTranscript{writer: transcript}

	defer func() {
		err = errors.Join(err, log.err)
		if err != nil {
			err = fmt.Errorf("command %q (transcript %#q):\n%w", command.Args, logPath, err)
		}
	}()

	if _, err = fmt.Fprintf(log, "$ %q\n", command.Args); err != nil {
		return "", nil, err
	}

	stdout := env.ReportFile()
	if env.DefaultReportFormat() == azldev.ReportFormatJSON || env.DefaultReportFormat() == azldev.ReportFormatCSV {
		stdout = os.Stderr
	}

	stderrWriters := []io.Writer{log, os.Stderr}
	if command.Stderr != nil {
		stderrWriters = append(stderrWriters, command.Stderr)
	}

	command.Stderr = io.MultiWriter(stderrWriters...)
	if !captureOutput {
		command.Stdout = io.MultiWriter(log, stdout)
	}

	wrapped, err := env.Command(command)
	if err != nil {
		return "", nil, err
	}

	if captureOutput {
		output, err = wrapped.RunAndGetOutput(env)
		_, writeErr := io.WriteString(log, output)
		err = errors.Join(err, writeErr)
	} else {
		err = wrapped.Run(env)
	}

	if command.ProcessState != nil && command.ProcessState.Exited() {
		code := command.ProcessState.ExitCode()
		exitCode = &code
	}

	return output, exitCode, err
}
