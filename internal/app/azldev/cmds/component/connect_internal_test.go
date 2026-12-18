// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/cmds/component"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnectValidationBeforeSetup(t *testing.T) {
	for _, test := range []struct {
		name  string
		flags []string
		want  string
	}{
		{"missing guest", []string{"--user", "tester", "--key", "key"}, "'--guest'"},
		{"missing user", []string{"--guest", "host", "--key", "key"}, "'--user'"},
		{"missing key", []string{"--guest", "host", "--user", "tester"}, "'--key'"},
		{"blank guest", []string{"--guest", " ", "--user", "tester", "--key", "key"}, "'--guest'"},
		{"negative port", []string{"--guest", "host", "--user", "tester", "--key", "key", "--port", "-1"}, "'--port'"},
		{"port zero", []string{"--guest", "host", "--user", "tester", "--key", "key", "--port", "0"}, "'--port'"},
		{"port too large", []string{"--guest", "host", "--user", "tester", "--key", "key", "--port", "65536"}, "'--port'"},
		{"missing key file", []string{"--guest", "host", "--user", "tester", "--key", "missing"}, "SSH key path"},
		{"directory key", []string{"--guest", "host", "--user", "tester", "--key", "/source"}, "regular file"},
		{"image", []string{"--image-path", ""}, "cannot be used"},
	} {
		t.Run(test.name, func(t *testing.T) {
			env := reportTestEnv(t)
			cmd := component.NewComponentTestCmd()
			cmd.SetArgs(append([]string{testTMTComponentName, "--provision", "connect"}, test.flags...))
			require.ErrorContains(t, cmd.ExecuteContext(env.Env), test.want)
			assert.Empty(t, env.CommandsExecuted)
			_, err := env.TestFS.Stat("/project/venv")
			require.Error(t, err)
		})
	}
}

func TestConnectionFlagsRejectedByOtherProvisioners(t *testing.T) {
	for _, provision := range []string{"virtual", "local"} {
		for _, flag := range []string{"guest", "key", "port"} {
			t.Run(provision+"/"+flag, func(t *testing.T) {
				env := reportTestEnv(t)
				cmd := component.NewComponentTestCmd()

				value := ""
				if flag == "port" {
					value = "22"
				}

				cmd.SetArgs([]string{testTMTComponentName, "--provision", provision, "--" + flag, value})
				require.ErrorContains(t, cmd.ExecuteContext(env.Env), "requires '--provision connect'")
				assert.Empty(t, env.CommandsExecuted)
			})
		}

		t.Run(provision+"/requires rpm", func(t *testing.T) {
			env := reportTestEnv(t)
			cmd := component.NewComponentTestCmd()
			cmd.SetArgs([]string{testTMTComponentName, "--provision", provision})
			require.ErrorContains(t, cmd.ExecuteContext(env.Env), "'--rpm' is required")
			assert.Empty(t, env.CommandsExecuted)
		})
	}
}

func TestVirtualUserOption(t *testing.T) {
	for _, test := range []struct {
		provision string
		user      string
		want      string
	}{
		{provision: "virtual", user: "", want: "must name a non-root account"},
		{provision: "virtual", user: " ", want: "must name a non-root account"},
		{provision: "virtual", user: "root", want: "must name a non-root account"},
		{provision: "local", user: "tester", want: "requires '--provision virtual'"},
	} {
		t.Run(test.provision+"/"+test.user, func(t *testing.T) {
			env := reportTestEnv(t)
			cmd := component.NewComponentTestCmd()
			cmd.SetArgs([]string{
				testTMTComponentName, "--provision", test.provision, "--user", test.user, "--rpm", testRPMPath,
			})

			require.ErrorContains(t, cmd.ExecuteContext(env.Env), test.want)
			assert.Empty(t, env.CommandsExecuted)
		})
	}

	env := reportTestEnv(t)
	cmd := component.NewComponentTestCmd()
	cmd.SetArgs([]string{
		testTMTComponentName, "--provision", "virtual", "--user", "tester",
		"--image-path", testImagePath, "--rpm", testRPMPath,
		"--source-dir", "/source", "--work-dir", "/project/work", "--plan", "/plans/all",
	})
	require.NoError(t, cmd.ExecuteContext(env.Env))

	var command []string

	for _, args := range env.CommandsExecuted {
		if filepath.Base(args[0]) == tmtProgram && slices.Contains(args, "run") {
			command = args
		}
	}

	userIndex := slices.Index(command, "--user")
	require.GreaterOrEqual(t, userIndex, 0)
	assert.Equal(t, "tester", command[userIndex+1])
}

func TestConnectCommandAndReports(t *testing.T) {
	for _, withRPM := range []bool{false, true} {
		for _, fail := range []bool{false, true} {
			t.Run(fmt.Sprintf("rpm=%t/failure=%t", withRPM, fail), func(t *testing.T) {
				env := reportTestEnv(t)
				require.NoError(t, fileutils.WriteFile(env.TestFS, "/project/key", []byte("key"), fileperms.PrivateFile))

				osEnv, ok := env.TestOSEnv.(*testctx.TestOSEnv)
				require.True(t, ok)
				osEnv.SetEnv("TMT_PLUGINS", "/caller/plugins")

				for key, value := range map[string]string{
					"TMT_SSH_STRICT_HOST_KEY_CHECKING": "yes",
					"TMT_SSH_USER_KNOWN_HOSTS_FILE":    "/trusted/known_hosts",
					"TMT_SSH_BATCH_MODE":               "yes",
					"TMT_SSH_CONNECT_TIMEOUT":          "30",
					"TMT_PLUGINS":                      "/caller/plugins",
				} {
					t.Setenv(key, value)
				}

				var output strings.Builder
				env.Env.SetReportFile(&output)

				called := false
				remoteRunRoot := ""
				env.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
					if filepath.Base(cmd.Args[0]) != tmtProgram {
						return nil
					}

					called = true
					native := cmd.Args[slices.Index(cmd.Args, "--id")+1]
					remoteRunRoot = filepath.Dir(native)

					port := "22"
					if withRPM {
						port = "22429"
					}

					want := []string{
						cmd.Args[0], "run", "--all", "--keep", "--id", native,
						"--workdir-root", filepath.Join(filepath.Dir(native), "workdir-root"), "plan",
						"provision", "--how", "connect", "--become",
						"--guest", "127.0.0.1", "--port", port, "--user", "tester", "--key", "/project/key",
					}
					if withRPM {
						want = append(want, "prepare", "--insert", "--how", "install", "--name",
							"azldev-candidate-rpms", "--package", testRPMPath)
					}

					want = append(want, "report", "--insert", "--how", "junit", "--name",
						"azldev-junit", "--no-include-output-log")
					assert.Equal(t, want, cmd.Args)

					// os/exec resolves duplicate variables before launching the child.
					effectiveEnv := cmd.Environ()
					pluginVar := ""

					for _, variable := range effectiveEnv {
						if strings.HasPrefix(variable, "TMT_PLUGINS=") {
							pluginVar = strings.TrimPrefix(variable, "TMT_PLUGINS=")
						}
					}

					generatedPluginDir := strings.SplitN(pluginVar, string(filepath.ListSeparator), 2)[0]
					assert.True(t, strings.HasPrefix(generatedPluginDir, "/work/azldev-test-"),
						"generated plugins should live with retained artifacts")
					assert.Equal(t, "tmt-plugins", filepath.Base(generatedPluginDir))
					assert.NotEqual(t, filepath.Join(remoteRunRoot, "tmt-plugins"), generatedPluginDir,
						"generated plugins should not be placed in the temporary run directory")

					for _, variable := range []string{
						"TMT_SSH_STRICT_HOST_KEY_CHECKING=yes", "TMT_SSH_USER_KNOWN_HOSTS_FILE=/trusted/known_hosts",
						"TMT_SSH_BATCH_MODE=yes", "TMT_SSH_CONNECT_TIMEOUT=30",
						"TMT_PLUGINS=" + generatedPluginDir + ":/caller/plugins",
					} {
						assert.True(t, slices.Contains(effectiveEnv, variable), "missing %s", variable)
					}

					require.NoError(t, fileutils.WriteFile(env.TestFS,
						filepath.Join(native, "report", "azldev-junit", "junit.xml"),
						[]byte("<testsuites/>"), fileperms.PrivateFile))

					if fail {
						return errors.New("tmt failed")
					}

					return nil
				}
				cmd := component.NewComponentTestCmd()

				args := []string{
					testTMTComponentName, "--provision", "connect", "--guest", "127.0.0.1",
					"--user", "tester", "--key", "key", "--source-dir", "/source", "--work-dir", "/work",
				}
				if withRPM {
					args = append(args, "--rpm", testRPMPath, "--port", "22429")
				}

				cmd.SetArgs(args)

				err := cmd.ExecuteContext(env.Env)
				if fail {
					require.ErrorContains(t, err, "tmt failed")
				} else {
					require.NoError(t, err)
				}

				require.True(t, called)

				var results []azldev.TestRunResult
				require.NoError(t, json.Unmarshal([]byte(output.String()), &results))
				require.Len(t, results, 1)
				require.Equal(t, []string{
					"001-hostname/native/report/azldev-junit/junit.xml",
				}, results[0].JUnit)
				_, err = env.TestFS.Stat(filepath.Join(results[0].ArtifactDir, results[0].JUnit[0]))
				require.NoError(t, err)
				require.NotEmpty(t, remoteRunRoot)
				_, err = env.TestFS.Stat(remoteRunRoot)
				require.ErrorIs(t, err, os.ErrNotExist)
			})
		}
	}
}
