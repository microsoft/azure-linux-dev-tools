// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package azldev_test

import (
	"runtime"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/mock"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createTestApp(t *testing.T) *azldev.App {
	t.Helper()

	testEnv := testutils.NewTestEnv(t)

	return azldev.NewApp(testEnv.TestInterfaces.FileSystemFactory, testEnv.TestInterfaces.OSEnvFactory)
}

func TestNewApp(t *testing.T) {
	app := createTestApp(t)

	// An empty app should not contain any top-level commands by default.
	// Commands are registered via OnAppInit functions in the main application.
	if assert.NotNil(t, app) {
		topLevelCommandNames, err := app.CommandNames()
		require.NoError(t, err)

		assert.Empty(t, topLevelCommandNames)
	}
}

func TestApp_AddTopLevelCommand(t *testing.T) {
	app := createTestApp(t)
	cmd := &cobra.Command{Use: "test-cmd"}

	app.AddTopLevelCommand(cmd)

	topLevelCommandNames, err := app.CommandNames()
	require.NoError(t, err)

	assert.Contains(t, topLevelCommandNames, "test-cmd")
}

func TestApp_Execute(t *testing.T) {
	app := createTestApp(t)

	ran := false
	cmd := &cobra.Command{
		Use: "test-cmd",
		RunE: func(cmd *cobra.Command, args []string) error {
			ran = true

			return nil
		},
	}

	app.AddTopLevelCommand(cmd)

	result := app.Execute([]string{"test-cmd"})
	assert.Zero(t, result)
	assert.True(t, ran)
}

func TestApp_UniqueMockRoot(t *testing.T) {
	for name, enabled := range map[string]bool{"default": false, "enabled": true} {
		t.Run(name, func(t *testing.T) {
			app := createTestApp(t)
			ran := false
			cmd := &cobra.Command{
				Use: "build",
				RunE: func(cmd *cobra.Command, _ []string) error {
					ran = true
					env, err := azldev.GetEnvFromCommand(cmd)
					require.NoError(t, err)

					runner := mock.NewRunner(env.WithMockRootComponents("curl"), "/mock.cfg")
					if enabled {
						assert.Regexp(t, `^bld-curl-[a-z2-7]{6}$`, runner.UniqueExtension())
					} else {
						assert.Empty(t, runner.UniqueExtension())
					}

					return nil
				},
			}
			app.AddTopLevelCommand(cmd)

			args := []string{"build"}
			if enabled {
				args = append(args, "--unique-mockroot")
			}

			assert.Zero(t, app.Execute(args))
			assert.True(t, ran)
		})
	}
}

func TestApp_RegisterPostInitCallback(t *testing.T) {
	app := createTestApp(t)

	callbackCalled := false
	callback := func(app *azldev.App, env *azldev.Env) error {
		callbackCalled = true

		return nil
	}

	app.RegisterPostInitCallback(callback)

	result := app.Execute([]string{})
	if assert.Zero(t, result) {
		assert.True(t, callbackCalled)
	}
}

func TestApp_VerboseShortOption(t *testing.T) {
	callbackCalled := false
	app := createTestApp(t)
	app.RegisterPostInitCallback(func(app *azldev.App, env *azldev.Env) error {
		assert.True(t, env.Verbose())

		callbackCalled = true

		return nil
	})

	app.Execute([]string{"-v"})
	assert.True(t, callbackCalled)
}

func TestApp_VerboseLongOption(t *testing.T) {
	callbackCalled := false
	app := createTestApp(t)
	app.RegisterPostInitCallback(func(app *azldev.App, env *azldev.Env) error {
		assert.True(t, env.Verbose())

		callbackCalled = true

		return nil
	})

	app.Execute([]string{"--verbose"})
	assert.True(t, callbackCalled)
}

func TestApp_QuietShortOption(t *testing.T) {
	callbackCalled := false
	app := createTestApp(t)
	app.RegisterPostInitCallback(func(app *azldev.App, env *azldev.Env) error {
		assert.True(t, env.Quiet())

		callbackCalled = true

		return nil
	})

	app.Execute([]string{"-q"})
	assert.True(t, callbackCalled)
}

func TestApp_QuietLongOption(t *testing.T) {
	callbackCalled := false
	app := createTestApp(t)
	app.RegisterPostInitCallback(func(app *azldev.App, env *azldev.Env) error {
		assert.True(t, env.Quiet())

		callbackCalled = true

		return nil
	})

	app.Execute([]string{"--quiet"})
	assert.True(t, callbackCalled)
}

func TestApp_PermissiveConfigOption(t *testing.T) {
	app := createTestApp(t)

	ran := false
	cmd := &cobra.Command{
		Use: "test-cmd",
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := azldev.GetEnvFromCommand(cmd)
			require.NoError(t, err)

			assert.True(t, env.PermissiveConfigParsing())

			ran = true

			return nil
		},
	}

	app.AddTopLevelCommand(cmd)

	result := app.Execute([]string{"--permissive-config", "test-cmd"})
	assert.Zero(t, result)
	assert.True(t, ran)
}

func TestApp_PermissiveConfigOption_DefaultFalse(t *testing.T) {
	app := createTestApp(t)

	ran := false
	cmd := &cobra.Command{
		Use: "test-cmd",
		RunE: func(cmd *cobra.Command, args []string) error {
			env, err := azldev.GetEnvFromCommand(cmd)
			require.NoError(t, err)

			assert.False(t, env.PermissiveConfigParsing())

			ran = true

			return nil
		},
	}

	app.AddTopLevelCommand(cmd)

	result := app.Execute([]string{"test-cmd"})
	assert.Zero(t, result)
	assert.True(t, ran)
}

func TestApp_DefaultDistroOverrides(t *testing.T) {
	testCases := []struct {
		name            string
		args            []string
		expectedName    string
		expectedVersion string
	}{
		{
			name: "no overrides",
			args: []string{"test-cmd"},
		},
		{
			name:         "distro only",
			args:         []string{"--default-distro", "my-distro", "test-cmd"},
			expectedName: "my-distro",
		},
		{
			name:            "version only",
			args:            []string{"--default-distro-version", "2.0", "test-cmd"},
			expectedVersion: "2.0",
		},
		{
			name:            "both",
			args:            []string{"--default-distro", "my-distro", "--default-distro-version", "2.0", "test-cmd"},
			expectedName:    "my-distro",
			expectedVersion: "2.0",
		},
		{
			name:            "assignment syntax",
			args:            []string{"test-cmd", "--default-distro=my-distro", "--default-distro-version=2.0"},
			expectedName:    "my-distro",
			expectedVersion: "2.0",
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			app := createTestApp(t)

			ran := false
			cmd := &cobra.Command{
				Use: "test-cmd",
				RunE: func(cmd *cobra.Command, _ []string) error {
					env, err := azldev.GetEnvFromCommand(cmd)
					require.NoError(t, err)

					assert.Equal(t, testCase.expectedName, env.Config().Project.DefaultDistro.Name)
					assert.Equal(t, testCase.expectedVersion, env.Config().Project.DefaultDistro.Version)

					ran = true

					return nil
				},
			}

			app.AddTopLevelCommand(cmd)

			assert.Zero(t, app.Execute(testCase.args))
			assert.True(t, ran)
		})
	}
}

func createTestAppWithDefaultDistro(t *testing.T) *azldev.App {
	t.Helper()

	testEnv := testutils.NewTestEnv(t)
	configText := "[project.default-distro]\nname = \"base-distro\"\nversion = \"9.0\"\n"
	require.NoError(t, fileutils.WriteFile(
		testEnv.TestFS, "/project/"+projectconfig.DefaultConfigFileName, []byte(configText), fileperms.PrivateFile,
	))

	return azldev.NewApp(testEnv.TestInterfaces.FileSystemFactory, testEnv.TestInterfaces.OSEnvFactory)
}

func executeAndCaptureDefaultDistro(t *testing.T, app *azldev.App, runs [][]string) []projectconfig.DistroReference {
	t.Helper()

	var observed []projectconfig.DistroReference

	app.AddTopLevelCommand(&cobra.Command{
		Use: "test-cmd",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, err := azldev.GetEnvFromCommand(cmd)
			require.NoError(t, err)

			observed = append(observed, env.Config().Project.DefaultDistro)

			return nil
		},
	})

	for _, args := range runs {
		assert.Zero(t, app.Execute(args))
	}

	require.Len(t, observed, len(runs))

	return observed
}

func TestApp_DefaultDistroOverridesKeepConfiguredValues(t *testing.T) {
	testCases := []struct {
		name     string
		args     []string
		expected projectconfig.DistroReference
	}{
		{
			name:     "no overrides",
			args:     []string{"test-cmd"},
			expected: projectconfig.DistroReference{Name: "base-distro", Version: "9.0"},
		},
		{
			name:     "distro only",
			args:     []string{"test-cmd", "--default-distro=my-distro"},
			expected: projectconfig.DistroReference{Name: "my-distro", Version: "9.0"},
		},
		{
			name:     "version only",
			args:     []string{"test-cmd", "--default-distro-version=2.0"},
			expected: projectconfig.DistroReference{Name: "base-distro", Version: "2.0"},
		},
		{
			name:     "both",
			args:     []string{"test-cmd", "--default-distro=my-distro", "--default-distro-version=2.0"},
			expected: projectconfig.DistroReference{Name: "my-distro", Version: "2.0"},
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			observed := executeAndCaptureDefaultDistro(t, createTestAppWithDefaultDistro(t), [][]string{testCase.args})

			assert.Equal(t, testCase.expected, observed[0])
		})
	}
}

func TestApp_DefaultDistroOverridesDoNotPersistAcrossExecutions(t *testing.T) {
	observed := executeAndCaptureDefaultDistro(t, createTestAppWithDefaultDistro(t), [][]string{
		{"test-cmd", "--default-distro=my-distro", "--default-distro-version=2.0"},
		{"test-cmd", "--default-distro=", "--default-distro-version="},
		{"test-cmd", "--default-distro-version=3.0"},
		{"test-cmd", "--default-distro=", "--default-distro-version="},
	})

	assert.Equal(t, projectconfig.DistroReference{Name: "my-distro", Version: "2.0"}, observed[0])
	assert.Equal(t, projectconfig.DistroReference{Name: "base-distro", Version: "9.0"}, observed[1])
	assert.Equal(t, projectconfig.DistroReference{Name: "base-distro", Version: "3.0"}, observed[2])
	assert.Equal(t, projectconfig.DistroReference{Name: "base-distro", Version: "9.0"}, observed[3])
}

func TestApp_ConcurrencyOption(t *testing.T) {
	testCases := []struct {
		name     string
		args     []string
		expected int
	}{
		{name: "defaults to logical CPU count", args: []string{"test-cmd"}, expected: runtime.NumCPU()},
		{name: "uses explicit value", args: []string{"--concurrency", "3", "test-cmd"}, expected: 3},
		{name: "supports assignment syntax", args: []string{"test-cmd", "--concurrency=7"}, expected: 7},
		{name: "zero selects logical CPU count", args: []string{"--concurrency=0", "test-cmd"}, expected: runtime.NumCPU()},
		{name: "negative value is clamped", args: []string{"--concurrency=-1", "test-cmd"}, expected: 1},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			app := createTestApp(t)

			ran := false
			cmd := &cobra.Command{
				Use: "test-cmd",
				RunE: func(cmd *cobra.Command, _ []string) error {
					env, err := azldev.GetEnvFromCommand(cmd)
					require.NoError(t, err)

					assert.Equal(t, testCase.expected, env.Concurrency())
					assert.Equal(t, testCase.expected, env.CPUBoundConcurrency())
					assert.Equal(t, 2*testCase.expected, env.IOBoundConcurrency())
					assert.Equal(t, 4*testCase.expected, env.FastConcurrency())

					ran = true

					return nil
				},
			}

			app.AddTopLevelCommand(cmd)

			assert.Zero(t, app.Execute(testCase.args))
			assert.True(t, ran)
		})
	}
}

func TestApp_RejectsRemovedWithoutLockfileFlag(t *testing.T) {
	testCases := []struct {
		name string
		args []string
	}{
		{name: "bare", args: []string{"--without-lockfile", "test-cmd"}},
		{name: "explicit true", args: []string{"--without-lockfile=true", "test-cmd"}},
		{name: "explicit false", args: []string{"--without-lockfile=false", "test-cmd"}},
		{name: "after command", args: []string{"test-cmd", "--without-lockfile"}},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			app := createTestApp(t)
			ran := false
			cmd := &cobra.Command{
				Use: "test-cmd",
				Run: func(_ *cobra.Command, _ []string) {
					ran = true
				},
			}
			app.AddTopLevelCommand(cmd)

			assert.NotZero(t, app.Execute(testCase.args))
			assert.False(t, ran)
		})
	}
}

// PreParseGlobalFlags is called both by the CLI entry point (before command
// registration) and by Execute; repeated calls must not accumulate state.
func TestApp_PreParseGlobalFlags_Idempotent(t *testing.T) {
	app := createTestApp(t)
	args := []string{"--config-file", "extra.toml", "test-cmd"}

	ran := false
	cmd := &cobra.Command{
		Use: "test-cmd",
		RunE: func(cmd *cobra.Command, _ []string) error {
			env, err := azldev.GetEnvFromCommand(cmd)
			require.NoError(t, err)

			assert.False(t, env.WithoutLockfile())

			ran = true

			return nil
		},
	}

	app.AddTopLevelCommand(cmd)
	app.PreParseGlobalFlags(args)
	app.PreParseGlobalFlags(args)

	// Execute pre-parses the same arguments a third time; a command that only
	// accumulated config files would fail to load its (nonexistent) extra file.
	assert.Zero(t, app.Execute(args))
	assert.True(t, ran)
}
