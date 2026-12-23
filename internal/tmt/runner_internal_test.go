// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package tmt

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type unreadableArtifactFS struct {
	opctx.FS
	blocked string
	err     error
}

type ownerWritableArtifactFS struct{ opctx.FS }

func (fs ownerWritableArtifactFS) Open(path string) (afero.File, error) {
	info, err := fs.Stat(path)
	if err != nil {
		return nil, err
	}

	if info.IsDir() && info.Mode()&fileperms.OwnerRead == 0 {
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
	}

	return fs.FS.Open(path)
}

func (fs ownerWritableArtifactFS) OpenFile(path string, flags int, mode os.FileMode) (afero.File, error) {
	if flags&os.O_CREATE != 0 {
		dir, err := fs.Stat(filepath.Dir(path))
		if err != nil {
			return nil, err
		}

		if dir.Mode()&fileperms.OwnerWriteSearch != fileperms.OwnerWriteSearch {
			return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrPermission}
		}
	}

	return fs.FS.OpenFile(path, flags, mode)
}

func (fs ownerWritableArtifactFS) RemoveAll(root string) error {
	if err := afero.Walk(fs.FS, root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if !info.IsDir() {
			dir, err := fs.Stat(filepath.Dir(path))
			if err != nil {
				return err
			}

			if dir.Mode()&fileperms.OwnerWriteSearch != fileperms.OwnerWriteSearch {
				return &os.PathError{Op: "remove", Path: path, Err: os.ErrPermission}
			}
		}

		return nil
	}); err != nil {
		return err
	}

	return fs.FS.RemoveAll(root)
}

func (fs unreadableArtifactFS) Open(path string) (afero.File, error) {
	if path == fs.blocked {
		return nil, &os.PathError{Op: "open", Path: path, Err: fs.err}
	}

	return fs.FS.Open(path)
}

func (fs unreadableArtifactFS) Stat(path string) (os.FileInfo, error) {
	if strings.HasPrefix(path, fs.blocked+string(filepath.Separator)) {
		return nil, &os.PathError{Op: "stat", Path: path, Err: fs.err}
	}

	return fs.FS.Stat(path)
}

func TestCollectTMTJUnitUnreadableDirectories(t *testing.T) {
	const (
		root   = "/owned"
		native = "/owned/native"
	)
	// Directory names here are legitimate plan hierarchy, not lifecycle steps.
	goodReport := "native/execute/data/report/nested/report/azldev-junit/junit.xml"
	otherReport := "native/other/report/azldev-junit/junit.xml"

	for _, testCase := range []struct {
		name, blocked string
		readErr       error
		want          []string
	}{
		{"private test data", "other/execute/data/private", os.ErrPermission, []string{goodReport, otherReport}},
		{
			"private payload named report", "other/execute/data/report", os.ErrPermission,
			[]string{goodReport, otherReport},
		},
		{"private report directory", "other/report", os.ErrPermission, []string{goodReport}},
		{"private reporter directory", "other/report/azldev-junit", os.ErrPermission, []string{goodReport}},
		{"private run directory", "", os.ErrPermission, []string{}},
		{"payload IO failure", "other/execute/data/private", io.ErrUnexpectedEOF, []string{goodReport, otherReport}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)

			var warnings strings.Builder

			prev := slog.Default()

			slog.SetDefault(slog.New(slog.NewTextHandler(&warnings, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			for _, path := range []string{goodReport, otherReport} {
				require.NoError(t, fileutils.WriteFile(env.TestFS, filepath.Join(root, path),
					[]byte("<testsuites/>"), fileperms.PrivateFile))
			}

			blocked := filepath.Join(native, testCase.blocked)
			require.NoError(t, env.TestFS.MkdirAll(blocked, fileperms.PrivateDir))

			reports := collectTMTJUnit(unreadableArtifactFS{
				FS: env.TestFS, blocked: blocked, err: testCase.readErr,
			}, root, native)

			assert.Equal(t, testCase.want, reports)
			assert.Contains(t, warnings.String(), "level=WARN")
			assert.Contains(t, warnings.String(), blocked)
			assert.Contains(t, warnings.String(), testCase.readErr.Error())
		})
	}
}

type reportSymlinkFS struct {
	opctx.FS
	link string
}

type reportSymlinkInfo struct{ os.FileInfo }

func (reportSymlinkInfo) Mode() os.FileMode { return os.ModeSymlink | fileperms.PublicFile }

func (fs reportSymlinkFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	info, err := fs.Stat(path)
	if err == nil && path == fs.link {
		info = reportSymlinkInfo{info}
	}

	return info, true, err
}

type nativeEntryModeFS struct {
	opctx.FS
	modes map[string]os.FileMode
}

type nativeEntryModeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (info nativeEntryModeInfo) Mode() os.FileMode { return info.mode }

func (fs nativeEntryModeFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	info, err := fs.Stat(path)
	if mode, ok := fs.modes[path]; err == nil && ok {
		info = nativeEntryModeInfo{FileInfo: info, mode: mode}
	}

	return info, true, err
}

func TestRemoteTMTRunUsesPrivateHostDirAndCopiesNativeArtifacts(t *testing.T) {
	commandFailure := errors.New("TMT command failed")
	seenHostRunDirs := map[string]struct{}{}

	for _, testCase := range []struct {
		name      string
		provision string
		keep      bool
		runErr    error
	}{
		{name: "connect cleans host directory", provision: ProvisionConnect},
		{name: "virtual copies artifacts on failure", provision: ProvisionVirtual, runErr: commandFailure},
		{name: "keep retains host directory", provision: ProvisionConnect, keep: true},
		{
			name: "keep retains host directory on failure", provision: ProvisionVirtual,
			keep: true, runErr: commandFailure,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			testEnv := testutils.NewTestEnv(t)
			require.NoError(t, fileutils.WriteFile(
				testEnv.TestFS, "/source/.fmf/version", []byte("1\n"), fileperms.PrivateFile,
			))

			modeFS := nativeEntryModeFS{FS: testEnv.TestFS, modes: map[string]os.FileMode{}}
			testEnv.TestFS = modeFS

			var log strings.Builder

			previousLogger := slog.Default()

			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(previousLogger) })

			testEnv.CmdFactory.RunAndGetOutputHandler = func(*exec.Cmd) (string, error) {
				return `[{"name":"/plans/smoke","provision":[{}]}]`, nil
			}

			var hostRunDir string

			testEnv.CmdFactory.RunHandler = func(command *exec.Cmd) error {
				require.NotNil(t, command.SysProcAttr)
				assert.True(t, command.SysProcAttr.Setpgid)
				assert.Equal(t, tmtTearDownDelay, command.WaitDelay)

				idIndex := slices.Index(command.Args, "--id")
				require.GreaterOrEqual(t, idIndex, 0)
				require.Less(t, idIndex+1, len(command.Args))

				hostNative := command.Args[idIndex+1]
				hostRunDir = filepath.Dir(hostNative)
				_, reused := seenHostRunDirs[hostRunDir]
				assert.False(t, reused)

				seenHostRunDirs[hostRunDir] = struct{}{}
				assert.Equal(t, tmtHostRunRoot, filepath.Dir(hostRunDir))
				assert.True(t, strings.HasPrefix(filepath.Base(hostRunDir), tmtHostRunPrefix))
				assert.Equal(t, "native", filepath.Base(hostNative))
				assert.Contains(t, command.Env, "TMPDIR="+filepath.Join(hostRunDir, tmtRunTempDir))

				if testCase.provision == ProvisionConnect {
					assert.Contains(t, command.Env, "AZLDEV_TMT_CONNECT_RUN_ROOT="+hostRunDir)
				} else {
					assert.Contains(t, command.Env, "AZLDEV_TMT_CONNECT_RUN_ROOT=")
				}

				rootInfo, err := testEnv.TestFS.Stat(hostRunDir)
				require.NoError(t, err)
				assert.Equal(t, fileperms.PrivateDir, rootInfo.Mode().Perm())

				tempInfo, err := testEnv.TestFS.Stat(filepath.Join(hostRunDir, tmtRunTempDir))
				require.NoError(t, err)
				assert.Equal(t, fileperms.PrivateDir, tempInfo.Mode().Perm())

				_, err = testEnv.TestFS.Stat(filepath.Join(hostRunDir, tmtHostSentinel))
				require.NoError(t, err)

				workdirRootIndex := slices.Index(command.Args, "--workdir-root")
				require.GreaterOrEqual(t, workdirRootIndex, 0)
				assert.Equal(t, filepath.Join(hostRunDir, "workdir-root"), command.Args[workdirRootIndex+1])

				report := filepath.Join(hostNative, "report", "azldev-junit", "junit.xml")
				require.NoError(t, fileutils.WriteFile(testEnv.TestFS, report, []byte("<testsuites/>"),
					fileperms.PrivateFile))
				require.NoError(t, fileutils.WriteFile(
					testEnv.TestFS, filepath.Join(hostNative, "symlink"), []byte("ignored"), fileperms.PrivateFile,
				))
				require.NoError(t, fileutils.WriteFile(
					testEnv.TestFS, filepath.Join(hostNative, "socket"), []byte("ignored"), fileperms.PrivateFile,
				))
				modeFS.modes[filepath.Join(hostNative, "symlink")] = os.ModeSymlink | fileperms.PublicFile
				modeFS.modes[filepath.Join(hostNative, "socket")] = os.ModeSocket | fileperms.PublicFile

				return testCase.runErr
			}

			settings := tmtRunSettings{
				WorkDir:        "/project/artifacts/001-smoke",
				TMTProgramPath: "/venv/bin/tmt",
				Provision:      testCase.provision,
				SourceDir:      "/source",
				KeepRunDir:     testCase.keep,
			}
			if testCase.provision == ProvisionVirtual {
				settings.ImagePath = "/project/image.qcow2"
				settings.Connection.User = "azureuser"
			}

			test := projectconfig.ResolvedTest{
				Name: "smoke",
				Definition: projectconfig.TestDefinition{
					Type: tmtProgram,
					Tmt: map[string]any{
						"plan": "/plans/smoke",
					},
				},
			}

			err := runOneTMTTest(testEnv.Env, test, settings, &azldev.TestRunResult{})
			if testCase.runErr != nil {
				require.ErrorIs(t, err, testCase.runErr)
			} else {
				require.NoError(t, err)
			}

			retainedNative := filepath.Join(settings.WorkDir, "native")
			report, err := fileutils.ReadFile(
				testEnv.TestFS, filepath.Join(retainedNative, "report", tmtJUnitPhase, "junit.xml"),
			)
			require.NoError(t, err)
			assert.Equal(t, "<testsuites/>", string(report))
			assert.Equal(t,
				[]string{filepath.ToSlash(filepath.Join("native", "report", tmtJUnitPhase, "junit.xml"))},
				collectTMTJUnit(testEnv.TestFS, settings.WorkDir, retainedNative),
			)
			_, err = testEnv.TestFS.Stat(filepath.Join(retainedNative, "symlink"))
			require.ErrorIs(t, err, fs.ErrNotExist)
			_, err = testEnv.TestFS.Stat(filepath.Join(retainedNative, "socket"))
			require.ErrorIs(t, err, fs.ErrNotExist)

			_, err = testEnv.TestFS.Stat(hostRunDir)
			if testCase.keep {
				require.NoError(t, err)
				assert.Contains(t, log.String(), hostRunDir)
			} else {
				assert.ErrorIs(t, err, fs.ErrNotExist)
			}
		})
	}
}

func TestConfigureRemoteTMTCommandSignalsProcessGroupOnce(t *testing.T) {
	process, err := os.FindProcess(12345)
	require.NoError(t, err)

	command := exec.CommandContext(t.Context(), "tmt")
	command.Process = process

	var signals []struct {
		pid int
		sig syscall.Signal
	}
	configureRemoteTMTCommand(command, func(pid int, sig syscall.Signal) error {
		signals = append(signals, struct {
			pid int
			sig syscall.Signal
		}{pid: pid, sig: sig})

		return nil
	})

	require.NotNil(t, command.Cancel)
	require.NoError(t, command.Cancel())
	require.NoError(t, command.Cancel())

	require.NotNil(t, command.SysProcAttr)
	assert.True(t, command.SysProcAttr.Setpgid)
	assert.Equal(t, 30*time.Second, command.WaitDelay)
	assert.Equal(t, []struct {
		pid int
		sig syscall.Signal
	}{{pid: -12345, sig: syscall.SIGTERM}}, signals)
}

func TestValidateRemoteTMTRunDir(t *testing.T) {
	require.NoError(t, validateRemoteTMTRunDir("/var/tmp/azldev-tmt-123456"))

	for _, runDir := range []string{
		"/var/tmp/azldev-tmt-",
		"/var/tmp/azldev-tmt-random",
		"/var/tmp/azldev-tmt-123/child",
		"/var/tmp/other-123",
		"/var/tmp/azldev-tmt-123/..",
		"var/tmp/azldev-tmt-123",
	} {
		require.Error(t, validateRemoteTMTRunDir(runDir), runDir)
	}
}

func TestFailedCopyPreservesNativeArtifacts(t *testing.T) {
	env := testutils.NewTestEnv(t)
	root, err := prepareRemoteTMTRunDir(env.Env)
	require.NoError(t, err)
	require.NoError(t, env.TestFS.Mkdir(filepath.Join(root, "native"), fileperms.PrivateDir))
	report := filepath.Join(root, "native", "results.yaml")
	require.NoError(t, fileutils.WriteFile(env.TestFS, report, []byte("results"), fileperms.PrivateFile))
	original := env.TestFS
	env.TestFS = unreadableArtifactFS{FS: original, blocked: filepath.Join(root, "native"), err: fs.ErrPermission}

	err = finishRemoteTMTRun(env.Env, root, tmtRunSettings{WorkDir: "/retained"})
	require.ErrorContains(t, err, root)
	require.ErrorIs(t, err, fs.ErrPermission)
	data, err := fileutils.ReadFile(original, report)
	require.NoError(t, err)
	assert.Equal(t, "results", string(data))
}

func TestFinishRemoteTMTRunPreservesReadOnlyArtifactsAndRemovesScratch(t *testing.T) {
	env := testutils.NewTestEnv(t)
	root, err := prepareRemoteTMTRunDir(env.Env)
	require.NoError(t, err)
	require.NoError(t, env.TestFS.Mkdir(filepath.Join(root, tmtRunTempDir, "empty"), fileperms.None))

	sourceDir := filepath.Join(root, "native")
	sourceChild := filepath.Join(sourceDir, "logs")
	require.NoError(t, fileutils.WriteFile(
		env.TestFS, filepath.Join(sourceChild, "output.txt"), []byte("result"), fileperms.PrivateFile,
	))
	require.NoError(t, env.TestFS.Chmod(sourceChild, fileperms.ReadOnlyDir))
	require.NoError(t, env.TestFS.Chmod(sourceDir, fileperms.ReadOnlyDir))
	env.TestFS = ownerWritableArtifactFS{FS: env.TestFS}

	const workDir = "/artifacts"
	require.NoError(t, finishRemoteTMTRun(env.Env, root, tmtRunSettings{WorkDir: workDir}))

	destination := filepath.Join(workDir, "native")
	retainedChild := filepath.Join(destination, "logs")
	data, err := fileutils.ReadFile(env.TestFS, filepath.Join(retainedChild, "output.txt"))
	require.NoError(t, err)
	assert.Equal(t, "result", string(data))

	for _, path := range []string{destination, retainedChild} {
		info, err := env.TestFS.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, fileperms.ReadOnlyDir, info.Mode().Perm(), path)
	}

	_, err = env.TestFS.Stat(root)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestPrepareRemoteTMTRunDirDryRunDoesNotCreateHostDirectory(t *testing.T) {
	testEnv := testutils.NewTestEnv(t)
	options := azldev.NewEnvOptions()
	options.ProjectDir = testProjectDir
	options.Config = testEnv.Config
	options.DryRunnable = azldev.NewAppDryRunnable(true)
	options.EventListener = testEnv.EventListener
	options.Interfaces = testEnv.TestInterfaces
	dryRunEnv := azldev.NewEnv(t.Context(), options)

	runDir, err := prepareRemoteTMTRunDir(dryRunEnv)

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(tmtHostRunRoot, tmtHostRunPrefix+"<dry-run>"), runDir)
	_, err = testEnv.TestFS.Stat(runDir)
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestRetainedTMTReportBoundaries(t *testing.T) {
	env := testutils.NewTestEnv(t)
	require.NoError(t, fileutils.WriteFile(
		env.TestFS, "/owned/native/junit.xml", []byte("<testsuites/>"), fileperms.PrivateFile,
	))

	for _, link := range []string{"/owned", "/owned/native", "/owned/native/junit.xml"} {
		_, err := retainedTMTReport(reportSymlinkFS{FS: env.TestFS, link: link}, "/owned", "/owned/native/junit.xml")
		require.ErrorContains(t, err, "symlink")
	}

	for _, path := range []string{"/outside", "/owned/../outside", "/owned/native", "/owned"} {
		_, err := retainedTMTReport(env.TestFS, "/owned", path)
		require.Error(t, err)
	}

	rel, err := retainedTMTReport(env.TestFS, "/owned", "/owned/native/junit.xml")
	require.NoError(t, err)
	assert.Equal(t, "native/junit.xml", rel)
}
