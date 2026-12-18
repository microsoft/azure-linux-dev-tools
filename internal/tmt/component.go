// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package tmt

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/prereqs"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/retry"
)

// Options holds options for running component TMT tests.
type Options struct {
	ImagePath  string
	RPMPaths   []string
	Tests      []string
	TestSource TestSource
	WorkDir    string
	Provision  string
	Connection ConnectionOptions
	KeepRunDir bool
	// SourceDir points tmt straight at a local fmf tree instead of cloning the
	// catalog 'source' — any directory with an fmf root works, whether produced
	// by 'azldev component render' (with render.skip-file-filter=true) or
	// 'azldev component prepare-sources'.
	SourceDir string
	// Plan overrides 'tmt.plan' from the catalog. Empty means tmt itself
	// discovers and runs every enabled plan it finds, instead of a fixed name
	// (the virtual provisioner is the one exception: it requires an explicit
	// plan, since hardware export is resolved per-plan).
	Plan string
	// FromSpec is deprecated: use SourceDir instead. When set, it resolves to
	// the component's rendered spec directory, preserving the pre-rename
	// '--from-spec' behavior for existing invocations.
	FromSpec bool
}

// TestSource selects which source category of component TMT mappings to run.
type TestSource string

const (
	TestSourceDistGit  TestSource = "dist-git"
	TestSourceExternal TestSource = "external"
)

type ConnectionOptions struct {
	Guest string
	Port  int
	User  string
	Key   string
}

type tmtSource struct {
	GitURL string `toml:"git-url"`
	Ref    string `toml:"ref"`
}

type tmtConfig struct {
	Source tmtSource `toml:"source"`
	// Plan is optional: empty means tmt discovers and runs every enabled plan
	// (mirrors Fedora Testing Farm's own default of no pinned plan name).
	Plan string `toml:"plan"`
}

type tmtPlanExport struct {
	Name      string           `json:"name"`
	Provision []map[string]any `json:"provision"`
}

// tmtRunSettings holds the fully resolved inputs shared by every test in a run.
type tmtRunSettings struct {
	ImagePath      string
	RPMs           []string
	WorkDir        string
	TMTProgramPath string
	Provision      string
	Connection     ConnectionOptions
	// SourceDir, when set, runs tmt straight from this local fmf tree instead of
	// cloning the catalog 'source' (see Options.SourceDir).
	SourceDir  string
	SetupLog   string
	KeepRunDir bool
}

const (
	tmtPythonProgram  = "python3"
	tmtVenvDirName    = "venv"
	tmtProgram        = "tmt"
	tmtProvisionLocal = "local"
	ProvisionVirtual  = "virtual"
	ProvisionConnect  = "connect"
	DefaultSSHPort    = 22
)

const (
	tmtCandidateRPMPrepareStepName = "azldev-candidate-rpms"
	tmtRequirementsFileName        = "requirements.txt"
	tmtPipRetryInitialDelay        = 10 * time.Second
	tmtDefaultGuestUser            = "azureuser"
)

//go:embed requirements.txt
var tmtRequirements []byte

const testcloudPluginTemplate = `import re

import tmt.steps.provision.testcloud as testcloud
from tmt.utils import ProvisionError

testcloud.TESTCLOUD_WORKAROUNDS.extend(%s)

# azldev uses non-root SSH keys, not testcloud's generated guest password.
for option, value in (("ssh_pwauth", "false"), ("disable_root", "true")):
	testcloud.USER_DATA, count = re.subn(
		rf"(?m)^{option}: (?:true|false)$",
		f"{option}: {value}",
		testcloud.USER_DATA,
	)
	if count != 1:
		raise ProvisionError(f"Cannot enforce key-only non-root SSH in testcloud user data: {option}.")

# This per-guest hook runs after the instance is configured but before its
# cloud-init seed is written. Do not put session-only rules in the global
# workaround list, which is also used by system-mode guests.
_azldev_original_prepare_ssh_key = testcloud.GuestTestcloud.prepare_ssh_key

def _azldev_bind_readiness_to_loopback(network):
	args = network.additional_qemu_args
	for index, (option, value) in enumerate(zip(args, args[1:]), start=1):
		if option != "-netdev":
			continue
		bound, count = re.subn(
			r"(^|,)hostfwd=tcp::([0-9]+)-:10022(?=,|$)",
			r"\1hostfwd=tcp:127.0.0.1:\2-:10022",
			value,
		)
		if count == 1:
			args[index] = bound
			return
	raise ProvisionError("Cannot bind the testcloud readiness forward to host loopback.")

def _azldev_prepare_ssh_key(self, *args, **kwargs):
	public_key = _azldev_original_prepare_ssh_key(self, *args, **kwargs)
	if self._domain.coreos:
		return public_key

	# testcloud serializes commands with repr(), so literal newlines would
	# become backslash-n text in cloud-init's single-quoted YAML strings.
	firewall_setup = (
		'set -eu; '
		'if ! command -v firewall-cmd >/dev/null 2>&1; then '
		'echo "azldev: firewall-cmd is absent; skipping guest firewall setup" >&2; '
		'exit 0; fi; '
		'if firewall_state=$(firewall-cmd --state 2>&1); then :; else '
		'status=$?; '
		'if [ "$status" -eq 252 ]; then '
		'echo "azldev: firewalld is inactive; skipping guest firewall setup" >&2; '
		'exit 0; fi; '
		'echo "azldev: failed to query guest firewalld: $firewall_state" >&2; '
		'exit "$status"; fi; '
	)
	rules = ["firewall-cmd --add-service=ssh"]
	if self.connection == "session":
		# testcloud 0.13.0 probes guest HTTP port 10022 before checking SSH.
		_azldev_bind_readiness_to_loopback(self._domain.network_configuration)
		# Save the rule first so a failed permanent update does not open the runtime port.
		rules.extend([
			"firewall-cmd --permanent --add-port=10022/tcp",
			"firewall-cmd --add-port=10022/tcp",
		])
	self._instance.workarounds.add(
		firewall_setup + " && ".join(rules)
		+ ' || { echo "azldev: failed to configure guest firewalld" >&2; exit 1; }'
	)
	return public_key

testcloud.GuestTestcloud.prepare_ssh_key = _azldev_prepare_ssh_key
`

const sshPullPlugin = `import os
import re
import shlex

from tmt.guest import GuestSsh
from tmt.utils import Command, GeneralError, ShellScript

# TMT pulls each finish task's data over the unprivileged SSH connection
# immediately after that task finishes. An appended finish task is therefore
# too late for an upstream task which creates a root-owned artifact, such as
# a copied audit.log. TMT installs setfacl for non-root guests using --become.
_azldev_original_pull = GuestSsh.pull

def _azldev_pull(self, source=None, destination=None, options=None):
	path = source or self.plan_workdir
	if not self.is_dry_run and self.user != "root":
		self.execute(Command("sudo", "setfacl", "-R", "-P", "-m", f"u:{self.user}:rX", "--", path), silent=True)
	return _azldev_original_pull(self, source=source, destination=destination, options=options)

GuestSsh.pull = _azldev_pull

_azldev_connect_run_root = os.environ.get("AZLDEV_TMT_CONNECT_RUN_ROOT")
if _azldev_connect_run_root and re.fullmatch(
	r"/var/tmp/azldev-tmt-[0-9]+", _azldev_connect_run_root
) is None:
	raise GeneralError(
		f"Invalid AZLDEV_TMT_CONNECT_RUN_ROOT '{_azldev_connect_run_root}'."
	)

_azldev_original_stop = GuestSsh.stop

def _azldev_stop(self, logger):
	# This hook runs from tmt's cleanup step, after the final finish and report
	# pulls. Check the host-only sentinel with the same privileges as removal
	# so an SSH user who cannot traverse the private host directory cannot bypass it.
	cleanup_error = None
	if _azldev_connect_run_root and not self.is_dry_run:
		cleanup = (
			'if test -e "$1/.azldev-tmt-host" || test -L "$1/.azldev-tmt-host"; then exit 0; fi\n'
			'rm -rf --one-file-system -- "$1"'
		)
		try:
			self.execute(
				ShellScript(shlex.join(["sudo", "-n", "sh", "-c", cleanup, "sh", _azldev_connect_run_root])),
				silent=True,
			)
		except BaseException as error:
			cleanup_error = error

	try:
		_azldev_original_stop(self, logger)
	except BaseException as stop_error:
		if cleanup_error is not None:
			raise GeneralError(
				f"Remote cleanup failed ({cleanup_error}); original SSH teardown also failed."
			) from stop_error
		raise

	if cleanup_error is not None:
		raise cleanup_error

GuestSsh.stop = _azldev_stop
`

// RunComponentTests runs the component's selected TMT tests with retained artifacts.
func RunComponentTests(
	env *azldev.Env, componentName string, options *Options,
) ([]azldev.TestRunResult, error) {
	if err := validateOptions(env, options); err != nil {
		return nil, err
	}

	connection, err := resolveConnection(env, options)
	if err != nil {
		return nil, err
	}

	imagePath, err := resolveTMTImagePath(env, options.Provision, options.ImagePath)
	if err != nil {
		return nil, err
	}

	rpms, err := absoluteRegularFiles(env, options.RPMPaths, "rpm")
	if err != nil {
		return nil, err
	}

	sourceDir, err := effectiveSourceDir(env, componentName, options)
	if err != nil {
		return nil, err
	}

	if sourceDir != "" {
		preflightWorkDir, err := componentTMTWorkDir(env, options.WorkDir)
		if err != nil {
			return nil, fmt.Errorf("resolve work directory:\n%w", err)
		}

		if dirsOverlap(sourceDir, preflightWorkDir) {
			return nil, fmt.Errorf(
				"'--source-dir' (%#q) and the work directory (%#q) must not overlap: azldev creates "+
					"per-test directories and TMT writes run artifacts under the work directory, which "+
					"would otherwise modify the supplied source tree", sourceDir, preflightWorkDir)
		}
	}

	resolved, err := resolveComponentTMTTests(
		env, componentName, options.Tests, sourceDir, options.Plan, options.TestSource,
	)
	if err != nil {
		return nil, err
	}

	// Preflight every selected test's decoded config against sourceDir and the
	// provisioner before any environment setup begins (venv creation, pip
	// install, cloning), so these deterministic input errors surface
	// immediately instead of after network work and on-disk artifacts.
	if err := preflightTMTTests(resolved, sourceDir, options.Provision); err != nil {
		return nil, err
	}

	// Validate the source dir up front so '--source-dir'/'--from-spec' fail fast,
	// before prepareTMTEnvironment creates a venv and pip-installs TMT under
	// --work-dir.
	if sourceDir != "" {
		if _, err := resolveSourceRunDir(env, sourceDir); err != nil {
			return nil, err
		}
	}

	settings := tmtRunSettings{
		ImagePath:  imagePath,
		RPMs:       rpms,
		Provision:  options.Provision,
		SourceDir:  sourceDir,
		Connection: connection,
		KeepRunDir: options.KeepRunDir,
	}

	return executeComponentTMTTests(env, options.WorkDir, resolved, settings)
}

func resolveConnection(env *azldev.Env, options *Options) (ConnectionOptions, error) {
	connection := options.Connection
	if options.Provision != ProvisionConnect {
		return connection, nil
	}

	keyPath, err := absoluteProjectPath(env.ProjectDir(), connection.Key)
	if err != nil {
		return connection, fmt.Errorf("resolve SSH key path:\n%w", err)
	}

	info, err := env.FS().Stat(keyPath)
	if err != nil {
		return connection, fmt.Errorf("SSH key path %#q:\n%w", keyPath, err)
	}

	if !info.Mode().IsRegular() {
		return connection, fmt.Errorf("SSH key path %#q must be a regular file", keyPath)
	}

	connection.Key = keyPath

	return connection, nil
}

func validateConnectionOptions(options *Options) error {
	if options.Provision != ProvisionConnect {
		return validateNonConnectOptions(options)
	}

	for _, field := range []struct{ name, value string }{
		{"guest", options.Connection.Guest}, {"user", options.Connection.User}, {"key", options.Connection.Key},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("'--%s' is required with '--provision connect'", field.name)
		}
	}

	if options.Connection.Port < 1 || options.Connection.Port > 65535 {
		return errors.New("'--port' must be between 1 and 65535")
	}

	return nil
}

func validateNonConnectOptions(options *Options) error {
	if options.Connection.Guest != "" || options.Connection.Key != "" ||
		(options.Connection.Port != 0 && options.Connection.Port != DefaultSSHPort) {
		return errors.New("'--guest', '--port', and '--key' require '--provision connect'")
	}

	if options.Connection.User != "" && options.Provision != ProvisionVirtual {
		return errors.New("'--user' requires '--provision virtual' or '--provision connect'")
	}

	if options.Connection.User != "" &&
		(strings.TrimSpace(options.Connection.User) == "" || options.Connection.User == "root") {
		return errors.New("'--user' must name a non-root account with '--provision virtual'")
	}

	if len(options.RPMPaths) == 0 {
		return errors.New("'--rpm' is required with '--provision virtual' or '--provision local'")
	}

	return nil
}

func validateOptions(env *azldev.Env, options *Options) error {
	if options.TestSource != "" && options.TestSource != TestSourceDistGit && options.TestSource != TestSourceExternal {
		return fmt.Errorf("invalid '--test-source' value %q; must be 'dist-git' or 'external'", options.TestSource)
	}

	if err := validateTMTProvisionOptions(options.Provision, options.ImagePath); err != nil {
		return err
	}

	if err := validateConnectionOptions(options); err != nil {
		return err
	}

	// The local provisioner runs the plan's prepare and execute steps directly on
	// this machine, so restrict it to the distribution the candidate RPMs target.
	if options.Provision == tmtProvisionLocal {
		if err := prereqs.RequireAzureLinux4(env); err != nil {
			return fmt.Errorf("validate local TMT provisioner host:\n%w", err)
		}

		// The --become flag in TMT args requires sudo for privilege escalation.
		if err := prereqs.RequireExecutable(env, "sudo", nil); err != nil {
			return fmt.Errorf("sudo is required for '--provision local':\n%w", err)
		}
	}

	return nil
}

func resolveTMTImagePath(env *azldev.Env, provision string, configuredImagePath string) (string, error) {
	if provision != ProvisionVirtual {
		return "", nil
	}

	if configuredImagePath == "" {
		return "", errors.New("'--image-path' is required with '--provision virtual'")
	}

	imagePath, err := absoluteProjectPath(env.ProjectDir(), configuredImagePath)
	if err != nil {
		return "", fmt.Errorf("resolve image path:\n%w", err)
	}

	info, err := env.FS().Stat(imagePath)
	if err != nil {
		return "", fmt.Errorf("image path %#q:\n%w", imagePath, err)
	}

	// The virtual provisioner copies the image into a testcloud overlay, so a
	// directory or device node would only fail once TMT is already running.
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("image path %#q must be a regular file, found %s", imagePath, info.Mode().Type())
	}

	return imagePath, nil
}

// effectiveSourceDir resolves the local fmf tree to run tmt from, honoring the
// deprecated '--from-spec' alongside '--source-dir'. '--from-spec' resolves to
// the component's rendered spec directory, matching its pre-rename behavior.
func effectiveSourceDir(env *azldev.Env, componentName string, options *Options) (string, error) {
	if !options.FromSpec {
		if options.SourceDir == "" {
			return "", nil
		}

		// Resolve relative to the project directory, like --image-path, --rpm,
		// and --work-dir: 'azldev -C' selects the project without changing the
		// process working directory, so a relative path must not be read as
		// relative to the caller's own directory.
		sourceDir, err := absoluteProjectPath(env.ProjectDir(), options.SourceDir)
		if err != nil {
			return "", fmt.Errorf("resolve source dir:\n%w", err)
		}

		return sourceDir, nil
	}

	if options.SourceDir != "" {
		return "", errors.New("'--from-spec' is deprecated and cannot be combined with '--source-dir'; " +
			"pass only '--source-dir'")
	}

	renderedSpecDir, err := resolveComponentRenderedSpecDir(env, componentName)
	if err != nil {
		return "", err
	}

	if renderedSpecDir == "" {
		return "", errors.New(
			"'--from-spec' requires a rendered spec directory; ensure 'project.rendered-specs-dir' is set")
	}

	return renderedSpecDir, nil
}

// resolveComponentRenderedSpecDir looks up the component's rendered spec
// directory (e.g. 'SPECS/c/curl'), as populated by the component resolver.
func resolveComponentRenderedSpecDir(env *azldev.Env, componentName string) (string, error) {
	resolver := components.NewResolver(env)

	set, err := resolver.FindComponents(&components.ComponentFilter{ComponentNamePatterns: []string{componentName}})
	if err != nil {
		return "", fmt.Errorf("resolve component %#q:\n%w", componentName, err)
	}

	if set.Len() != 1 {
		return "", fmt.Errorf("expected exactly one component named %#q, found %d", componentName, set.Len())
	}

	return set.Components()[0].GetConfig().RenderedSpecDir, nil
}

func resolveComponentTMTTests(
	env *azldev.Env,
	componentName string,
	selectors []string,
	sourceDir string,
	planOverride string,
	testSource TestSource,
) ([]projectconfig.ResolvedTest, error) {
	resolver := components.NewResolver(env)

	set, err := resolver.FindComponents(&components.ComponentFilter{ComponentNamePatterns: []string{componentName}})
	if err != nil {
		return nil, fmt.Errorf("resolve component %#q:\n%w", componentName, err)
	}

	if set.Len() != 1 {
		return nil, fmt.Errorf("expected exactly one component named %#q, found %d", componentName, set.Len())
	}

	componentConfig := set.Components()[0].GetConfig()

	allTests, err := env.Config().ResolveComponentTests(componentConfig)
	if err != nil {
		return nil, fmt.Errorf("resolve tests for component %#q:\n%w", componentName, err)
	}

	// Resolve test names before choosing a source category so --test can itself
	// disambiguate mixed mappings when all selected names use the same source.
	selected := selectTMTTests(allTests, selectors, "")

	explicitTestSource := testSource != ""
	if testSource == "" {
		testSource = inferComponentTestSource(componentName, allTests, selected, sourceDir)
	}

	resolved := selectTMTTests(selected, nil, testSource)
	if len(selectors) > 0 && len(resolved) != len(selected) {
		return nil, fmt.Errorf(
			"component %#q has explicitly selected TMT tests that do not match '--test-source %s'",
			componentName, testSource)
	}

	switch {
	case len(resolved) > 0:
		// Use the selected catalog test(s) as-is.
	case len(selectors) > 0 || explicitTestSource:
		return nil, fmt.Errorf("component %#q has no selected TMT tests", componentName)
	case sourceDir == "":
		return nil, fmt.Errorf(
			"component %#q has no TMT tests in the catalog; pass '--source-dir' to run an ad-hoc test", componentName)
	default:
		// No catalog [tests.X] entry at all is fine when the caller supplies the
		// test source directly: synthesize one ad-hoc test named after the
		// component itself, with no 'source' (unused once a source dir is given).
		resolved = []projectconfig.ResolvedTest{{
			Name:       componentName,
			Definition: projectconfig.TestDefinition{Type: tmtProgram, Tmt: map[string]any{"plan": planOverride}},
		}}
	}

	if planOverride != "" {
		resolved = overrideTMTPlan(resolved, planOverride)
	}

	return resolved, nil
}

func inferComponentTestSource(
	componentName string,
	allTests []projectconfig.ResolvedTest,
	selected []projectconfig.ResolvedTest,
	sourceDir string,
) TestSource {
	hasDistGit, hasExternal := componentTMTSourceKinds(allTests)
	if hasDistGit && hasExternal {
		slog.Warn("component has both dist-git and external TMT mappings; azldev is selecting one source category",
			"component", componentName,
			"hint", "pass '--test-source dist-git' or '--test-source external' to choose explicitly")

		selectedDistGit, selectedExternal := componentTMTSourceKinds(selected)
		switch {
		case selectedDistGit && !selectedExternal:
			return TestSourceDistGit
		case selectedExternal && !selectedDistGit:
			return TestSourceExternal
		case sourceDir != "":
			return TestSourceDistGit
		default:
			return TestSourceExternal
		}
	}

	if hasDistGit {
		return TestSourceDistGit
	}

	if hasExternal {
		return TestSourceExternal
	}

	return ""
}

func componentTMTSourceKinds(tests []projectconfig.ResolvedTest) (hasDistGit, hasExternal bool) {
	for _, test := range tests {
		if test.Definition.Type != tmtProgram {
			continue
		}

		if _, external := test.Definition.Tmt["source"]; external {
			hasExternal = true
		} else {
			hasDistGit = true
		}
	}

	return hasDistGit, hasExternal
}

// overrideTMTPlan returns a copy of tests with 'tmt.plan' set to plan,
// regardless of whatever the catalog declared. Copies each test's Tmt map
// before mutating it, since it may be shared with the loaded project config.
func overrideTMTPlan(tests []projectconfig.ResolvedTest, plan string) []projectconfig.ResolvedTest {
	result := make([]projectconfig.ResolvedTest, len(tests))

	for index, test := range tests {
		tmt := make(map[string]any, len(test.Definition.Tmt)+1)
		for key, value := range test.Definition.Tmt {
			tmt[key] = value
		}

		tmt["plan"] = plan
		test.Definition.Tmt = tmt
		result[index] = test
	}

	return result
}

func prepareTMTEnvironment(
	env *azldev.Env, configuredWorkDir string, provision string, fromSourceDir bool, setupLog string,
) (string, string, error) {
	workDir, err := componentTMTWorkDir(env, configuredWorkDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve work directory:\n%w", err)
	}

	tmtProgramPath := filepath.Join(workDir, "tmt", tmtVenvDirName, "bin", tmtProgram)
	if env.DryRun() {
		return workDir, tmtProgramPath, nil
	}

	if err := env.FS().MkdirAll(workDir, fileperms.PublicDir); err != nil {
		return "", "", fmt.Errorf("create work directory:\n%w", err)
	}

	tmtProgramPath, err = ensureTMTVenv(env, workDir, provision, fromSourceDir, setupLog)
	if err != nil {
		return "", "", err
	}

	return workDir, tmtProgramPath, nil
}

// ensureTMTVenv creates or reuses an isolated TMT installation. This follows
// the local LISA runner pattern: Python (and git, unless --source-dir avoids
// cloning) are explicit host prerequisites, while the test framework itself is
// installed in a venv under the selected work directory rather than assumed to
// be packaged by the host distribution. For virtual provisioning, the testcloud
// plugin supplies provisioner support. Both modes include native JUnit export.
func ensureTMTVenv(
	env *azldev.Env, workDir string, provision string, fromSourceDir bool, setupLog string,
) (string, error) {
	if err := prereqs.RequireExecutable(env, tmtPythonProgram, nil); err != nil {
		return "", fmt.Errorf("python3 is required to run TMT tests:\n%w", err)
	}

	// --source-dir runs the plan from a local fmf tree and never clones, so git
	// is only a prerequisite for the default (clone) path.
	if !fromSourceDir {
		if err := prereqs.RequireExecutable(env, "git", nil); err != nil {
			return "", fmt.Errorf("git is required to clone TMT test metadata:\n%w", err)
		}
	}

	venvDir := filepath.Join(workDir, "tmt", tmtVenvDirName)
	venvPython := filepath.Join(venvDir, "bin", tmtPythonProgram)
	tmtProgramPath := filepath.Join(venvDir, "bin", tmtProgram)

	venvExists, err := fileutils.Exists(env.FS(), venvPython)
	if err != nil {
		return "", fmt.Errorf("check TMT venv at %#q:\n%w", venvDir, err)
	}

	if !venvExists {
		slog.Info("Creating TMT Python venv", slog.String("path", venvDir))

		if err := runHostCommand(env, setupLog, "", tmtPythonProgram, "-m", "venv", venvDir); err != nil {
			return "", fmt.Errorf("create TMT Python venv at %#q:\n%w", venvDir, err)
		}
	} else {
		slog.Info("Reusing TMT Python venv", slog.String("path", venvDir))
	}

	requirement := tmtInstallRequirement(provision)

	requirementsPath := filepath.Join(filepath.Dir(venvDir), tmtRequirementsFileName)
	if err := fileutils.WriteFile(env.FS(), requirementsPath, tmtRequirements, fileperms.PrivateFile); err != nil {
		return "", fmt.Errorf("write TMT requirements:\n%w", err)
	}

	slog.Info(
		"Installing TMT",
		slog.String("venv", venvDir),
		slog.String("requirement", requirement),
		slog.String("constraints", requirementsPath),
	)

	if err := installTMT(env, setupLog, venvPython, requirementsPath, requirement); err != nil {
		return "", fmt.Errorf("install TMT:\n%w", err)
	}

	return tmtProgramPath, nil
}

func installTMT(
	env *azldev.Env, setupLog string, venvPython string, requirementsPath string, requirement string,
) error {
	retryConfig := retry.DefaultConfig()
	retryConfig.MaxAttempts = env.NetworkRetries()
	retryConfig.InitialDelay = tmtPipRetryInitialDelay

	var terminalErr error

	err := retry.Do(env, retryConfig, func() error {
		var diagnostics strings.Builder

		command := exec.CommandContext(
			env, venvPython, "-m", "pip", "install", "--quiet",
			"--constraint", requirementsPath, requirement,
		)

		command.Stderr = &diagnostics

		_, _, commandErr := runCapturedTMTCommand(env, command, setupLog, false)
		if commandErr == nil {
			return nil
		}

		if !retryableTMTPipDiagnostics(diagnostics.String()) {
			// retry.Do retries every non-nil error. Preserve permanent failures separately.
			terminalErr = commandErr

			return nil
		}

		return commandErr
	})

	if terminalErr != nil {
		return terminalErr
	}

	if err != nil {
		return fmt.Errorf("retry TMT pip install:\n%w", err)
	}

	return nil
}

var pipHTTPFailure = regexp.MustCompile(`(?i)\b(?:http(?: error)?|error:|too many) (?:404|5\d\d)\b`)

func retryableTMTPipDiagnostics(diagnostics string) bool {
	// With '--quiet', pip can hide an index-page error behind a missing distribution.
	return pipHTTPFailure.MatchString(diagnostics) ||
		strings.Contains(strings.ToLower(diagnostics), "no matching distribution found")
}

func tmtInstallRequirement(provision string) string {
	if provision == ProvisionVirtual {
		return "tmt[provision-virtual,report-junit]"
	}

	return "tmt[report-junit]"
}

func componentTMTWorkDir(env *azldev.Env, configuredWorkDir string) (string, error) {
	if configuredWorkDir == "" {
		if env.WorkDir() != "" {
			return filepath.Join(env.WorkDir(), "tmt"), nil
		}

		workDir, err := env.OSEnv().Getwd()
		if err != nil {
			return "", fmt.Errorf("get current working directory:\n%w", err)
		}

		return workDir, nil
	}

	return absoluteProjectPath(env.ProjectDir(), configuredWorkDir)
}

func absoluteProjectPath(projectDir string, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(projectDir, path)
	}

	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("make path %#q absolute:\n%w", path, err)
	}

	return absolutePath, nil
}

// dirsOverlap reports whether a and b are the same directory, or one contains
// the other. Both must already be absolute.
func dirsOverlap(a string, b string) bool {
	return isAncestorOrSame(a, b) || isAncestorOrSame(b, a)
}

// isAncestorOrSame reports whether path is ancestor itself, or nested under it.
func isAncestorOrSame(ancestor string, path string) bool {
	ancestor = filepath.Clean(ancestor)
	path = filepath.Clean(path)

	if ancestor == path {
		return true
	}

	rel, err := filepath.Rel(ancestor, path)
	if err != nil {
		return false
	}

	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func absoluteRegularFiles(env *azldev.Env, paths []string, kind string) ([]string, error) {
	result := make([]string, 0, len(paths))
	for _, path := range paths {
		pattern, err := absoluteProjectPath(env.ProjectDir(), path)
		if err != nil {
			return nil, fmt.Errorf("resolve %s path %#q:\n%w", kind, path, err)
		}

		matches, err := fileutils.Glob(env.FS(), pattern,
			doublestar.WithFilesOnly(),
			doublestar.WithFailOnIOErrors(),
		)
		if err != nil {
			return nil, fmt.Errorf("expand %s path pattern %#q:\n%w", kind, path, err)
		}

		if len(matches) == 0 {
			return nil, fmt.Errorf("%s path pattern %#q matched no files", kind, path)
		}

		sort.Strings(matches)
		result = append(result, matches...)
	}

	return result, nil
}

// preflightTMTTests validates every selected test's decoded tmt config against
// sourceDir and the provisioner before RunComponentTests prepares the TMT
// environment (venv creation, pip install) or runOneTMTTest clones metadata.
// Mirrors the equivalent checks in runOneTMTTest, run here up front so these
// deterministic input errors (missing source, missing plan for the virtual
// provisioner) surface immediately rather than after network work and
// on-disk artifacts.
func preflightTMTTests(resolved []projectconfig.ResolvedTest, sourceDir string, provision string) error {
	for _, test := range resolved {
		config, err := decodeTMTConfig(test.Definition.Tmt)
		if err != nil {
			return err
		}

		if err := validateTMTTestName(test.Name); err != nil {
			return err
		}

		if sourceDir == "" && (config.Source.GitURL == "" || config.Source.Ref == "") {
			return fmt.Errorf("test %#q: 'tmt.source' (git-url, ref) is required unless '--source-dir' is set", test.Name)
		}

		if provision == ProvisionVirtual && config.Plan == "" {
			return fmt.Errorf(
				"test %#q: 'tmt.plan' (or '--plan') is required with '--provision virtual'; "+
					"hardware constraints are resolved per-plan", test.Name)
		}
	}

	return nil
}

func selectTMTTests(
	tests []projectconfig.ResolvedTest,
	selectors []string,
	testSource TestSource,
) []projectconfig.ResolvedTest {
	result := make([]projectconfig.ResolvedTest, 0, len(tests))
	for _, test := range tests {
		if test.Definition.Type != tmtProgram {
			continue
		}

		_, external := test.Definition.Tmt["source"]
		if (testSource == TestSourceExternal) != external && testSource != "" {
			continue
		}

		if len(selectors) == 0 || slices.Contains(selectors, test.Name) {
			result = append(result, test)
		}
	}

	return result
}

func runOneTMTTest(
	env *azldev.Env, test projectconfig.ResolvedTest, settings tmtRunSettings, result *azldev.TestRunResult,
) error {
	config, err := decodeTMTConfig(test.Definition.Tmt)
	if err != nil {
		return err
	}

	if err := validateTMTTestName(test.Name); err != nil {
		return err
	}

	if settings.SourceDir == "" && (config.Source.GitURL == "" || config.Source.Ref == "") {
		return fmt.Errorf("test %#q: 'tmt.source' (git-url, ref) is required unless '--source-dir' is set", test.Name)
	}

	testDir := settings.WorkDir
	repoDir := filepath.Join(testDir, "repo")

	pluginDir, err := prepareTMTTestDir(env, testDir, settings)
	if err != nil {
		return err
	}

	// runDir is the fmf tree tmt runs against: either the freshly cloned catalog
	// source (default) or a local fmf tree (--source-dir).
	runDir := repoDir
	if settings.SourceDir != "" {
		runDir, err = resolveSourceRunDir(env, settings.SourceDir)
		if err != nil {
			return err
		}
	} else {
		if err := runHostCommand(
			env, settings.SetupLog, testDir, "git", "clone", "--no-checkout", config.Source.GitURL, repoDir,
		); err != nil {
			return fmt.Errorf("clone test metadata:\n%w", err)
		}

		if err := runHostCommand(
			env, settings.SetupLog, repoDir, "git", "checkout", "--detach", config.Source.Ref,
		); err != nil {
			return fmt.Errorf("checkout test metadata:\n%w", err)
		}
	}

	var hardwareArgs []string

	if settings.Provision == ProvisionVirtual {
		if config.Plan == "" {
			return fmt.Errorf(
				"test %#q: 'tmt.plan' (or '--plan') is required with '--provision virtual'; "+
					"hardware constraints are resolved per-plan", test.Name)
		}

		hardwareArgs, err = resolveVirtualProvision(env, runDir, config.Plan, &settings)
		if err != nil {
			return err
		}
	}

	return executeTMTPlan(env, settings, result, config, runDir, pluginDir, hardwareArgs)
}

func executeTMTPlan(
	env *azldev.Env, settings tmtRunSettings, result *azldev.TestRunResult, config tmtConfig,
	runDir, pluginDir string, hardwareArgs []string,
) (err error) {
	testDir := settings.WorkDir
	tmtWorkDir := filepath.Join(testDir, "native")

	tmtRunDir := ""
	if settings.Provision == ProvisionVirtual || settings.Provision == ProvisionConnect {
		tmtRunDir, err = prepareRemoteTMTRunDir(env)
		if err != nil {
			return err
		}

		tmtWorkDir = filepath.Join(tmtRunDir, "native")

		defer func() {
			err = errors.Join(err, finishRemoteTMTRun(env, tmtRunDir, settings))
		}()
	}

	args := componentTMTArgs(config, tmtWorkDir, settings, hardwareArgs)

	result.ExitCode, err = runTMTCommand(
		env, filepath.Join(testDir, "runner.log"), runDir, pluginDir, settings.TMTProgramPath,
		settings.Provision, tmtRunDir, args...,
	)

	return err
}

func resolveVirtualProvision(
	env *azldev.Env, runDir, planName string, settings *tmtRunSettings,
) ([]string, error) {
	provision, err := exportedPlanProvision(env, runDir, settings.TMTProgramPath, planName, settings.SetupLog)
	if err != nil {
		return nil, fmt.Errorf("resolve provisioning for TMT plan %#q:\n%w", planName, err)
	}

	hardware, _ := provision["hardware"].(map[string]any)

	args, err := mergePlanHardwareArgs(hardware)
	if err != nil {
		return nil, fmt.Errorf("resolve hardware for TMT plan %#q:\n%w", planName, err)
	}

	if settings.Connection.User == "" {
		user, _ := provision["user"].(string)

		settings.Connection.User = user
		if user == "" || user == "root" {
			settings.Connection.User = tmtDefaultGuestUser
		}
	}

	return args, nil
}

// resolveSourceRunDir validates that the given directory carries an fmf root,
// returning it as the tmt run directory. It backs the --source-dir flow,
// which runs a plan straight from a local fmf tree — the output of either
// 'azldev component render' (with 'render.skip-file-filter = true') or
// 'azldev component prepare-sources' — instead of cloning the catalog
// 'source'. tmt writes its run artifacts under a separate --workdir-root, so
// the given tree is only read.
func resolveSourceRunDir(env *azldev.Env, sourceDir string) (string, error) {
	fmfVersion := filepath.Join(sourceDir, ".fmf", "version")

	// Require a regular file: fmf's version marker is a file, and a directory (or
	// other node) at this path is not valid fmf metadata.
	info, err := env.FS().Stat(fmfVersion)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf(
				"no fmf metadata in %#q (missing %#q); produce it with 'azldev component render' "+
					"(with 'render.skip-file-filter = true') or 'azldev component prepare-sources' first",
				sourceDir, filepath.Join(".fmf", "version"))
		}

		return "", fmt.Errorf("check fmf root %#q:\n%w", fmfVersion, err)
	}

	if !info.Mode().IsRegular() {
		return "", fmt.Errorf(
			"invalid fmf metadata in %#q: %#q must be a regular file",
			sourceDir, filepath.Join(".fmf", "version"))
	}

	return sourceDir, nil
}

// prepareTMTTestDir creates the per-test directory and any provisioner plugins.
func prepareTMTTestDir(env *azldev.Env, testDir string, settings tmtRunSettings) (string, error) {
	if env.DryRun() {
		return "", nil
	}

	if err := env.FS().MkdirAll(testDir, fileperms.PublicDir); err != nil {
		return "", fmt.Errorf("create test directory:\n%w", err)
	}

	if settings.Provision != ProvisionVirtual && settings.Provision != ProvisionConnect {
		return "", nil
	}

	pluginDir := filepath.Join(testDir, "tmt-plugins")
	if err := env.FS().MkdirAll(pluginDir, fileperms.PublicDir); err != nil {
		return "", fmt.Errorf("create TMT plugin directory:\n%w", err)
	}

	pluginPath := filepath.Join(pluginDir, "azldev_ssh.py")
	if err := fileutils.WriteFile(env.FS(), pluginPath, []byte(sshPullPlugin), fileperms.PrivateFile); err != nil {
		return "", fmt.Errorf("write SSH artifact plugin:\n%w", err)
	}

	if settings.Provision == ProvisionVirtual {
		if err := writeTestcloudPlugin(env, pluginDir); err != nil {
			return "", fmt.Errorf("write testcloud cloud-init plugin:\n%w", err)
		}
	}

	return pluginDir, nil
}

func validateTMTTestName(name string) error {
	if name == "" || name == "." || name == ".." ||
		filepath.IsAbs(name) || filepath.Clean(name) != name || strings.ContainsAny(name, `/\`) {
		return fmt.Errorf("invalid test name %#q: must be a simple name (no path separators)", name)
	}

	return nil
}

// componentTMTArgs builds a run which changes only the provisioner and adds the
// candidate RPM installation. In particular, it deliberately leaves discover,
// and execute to the selected plan, and retains its existing reporters.
func componentTMTArgs(
	config tmtConfig,
	tmtWorkDir string,
	settings tmtRunSettings,
	hardwareArgs []string,
) []string {
	args := make([]string, 0, 32+len(hardwareArgs)+len(settings.RPMs))

	// All provisioners need --become: candidate RPM installation and most plans'
	// execute steps require root, and neither the testcloud guest user nor the
	// invoking local user is root. TMT escalates with passwordless sudo.
	args = append(args, "run", "--all", "--keep", "--id", tmtWorkDir,
		"--workdir-root", filepath.Join(filepath.Dir(tmtWorkDir), "workdir-root"))

	// Omitting '--name' entirely (plan empty) makes tmt discover and run every
	// enabled plan it finds — the same default Fedora's own Testing Farm uses,
	// instead of a fixed guessed name.
	if config.Plan != "" {
		args = append(args, "plan", "--name", exactPlanNamePattern(config.Plan))
	} else {
		args = append(args, "plan")
	}

	args = append(args, "provision", "--how", settings.Provision, "--become")
	if settings.Provision == ProvisionConnect {
		args = append(args, "--guest", settings.Connection.Guest, "--port", strconv.Itoa(settings.Connection.Port),
			"--user", settings.Connection.User, "--key", settings.Connection.Key)
	}

	// Only the virtual provisioner boots an image, so the disk and hardware
	// constraints are meaningless for a local run.
	if settings.Provision == ProvisionVirtual {
		args = append(args, "--image", settings.ImagePath, "--user", settings.Connection.User)

		// Emit hardware constraints from the plan, plus boot.method for UEFI.
		for _, hardwareArg := range hardwareArgs {
			args = append(args, "--hardware", hardwareArg)
		}
	}

	// Insert a distinct step rather than updating the plan's preparation. An
	// update can inherit a plan entry's `when` conditions and skip candidate
	// RPM installation entirely.
	if len(settings.RPMs) > 0 {
		args = append(args, "prepare", "--insert", "--how", "install", "--name", tmtCandidateRPMPrepareStepName)
	}

	for _, rpm := range settings.RPMs {
		args = append(args, "--package", rpm)
	}

	args = append(args, "report", "--insert", "--how", "junit", "--name", tmtJUnitPhase, "--no-include-output-log")

	return args
}

// exactPlanNamePattern returns a regular expression matching only the plan
// named plan. TMT treats plan names passed to 'run plan --name' and to
// 'plan export' as regular expressions searched anywhere in each plan's name,
// so a bare '/plans/tests' also selects a sibling such as '/plans/tests-10m'.
func exactPlanNamePattern(plan string) string {
	return "^" + regexp.QuoteMeta(plan) + "$"
}

func exportedPlanProvision(
	env *azldev.Env, repoDir string, tmtProgramPath string, plan string, setupLog string,
) (map[string]any, error) {
	if env.DryRun() {
		return map[string]any{}, nil
	}

	output, err := runHostCommandOutput(
		env, setupLog, repoDir, tmtProgramPath, "plan", "export", exactPlanNamePattern(plan), "--how", "json",
	)
	if err != nil {
		return nil, err
	}

	var plans []tmtPlanExport
	if err := json.Unmarshal(output, &plans); err != nil {
		return nil, fmt.Errorf("decode tmt plan export output:\n%w", err)
	}

	var selected *tmtPlanExport

	for index := range plans {
		if plans[index].Name != plan {
			continue
		}

		if selected != nil {
			return nil, fmt.Errorf("multiple exported plans are named %#q", plan)
		}

		selected = &plans[index]
	}

	if selected == nil {
		return nil, fmt.Errorf("plan %#q was not returned by tmt plan export", plan)
	}

	if len(selected.Provision) > 0 {
		return selected.Provision[0], nil
	}

	return map[string]any{}, nil
}

func mergePlanHardwareArgs(hardware map[string]any) ([]string, error) {
	constraints, err := flattenHardwareConstraints("", hardware)
	if err != nil {
		return nil, err
	}

	args := make([]string, 0, len(constraints)+1)
	for _, constraint := range constraints {
		// Skip any boot.method from the plan; we hardcode UEFI below.
		if strings.HasPrefix(constraint, "boot.method ") {
			continue
		}

		args = append(args, constraint)
	}

	args = append(args, "boot.method = uefi")

	return args, nil
}

// flattenHardwareConstraints converts the JSON-shaped TMT hardware block into
// the constraint syntax accepted by --hardware. Lists use TMT's indexed syntax,
// e.g. disk[0].size >= 512 GB. Boolean expressions cannot be represented by
// the CLI's flat syntax without changing their meaning, so reject them rather
// than silently weakening a test plan.
//
//nolint:cyclop // Each supported JSON type has distinct constraint serialization.
func flattenHardwareConstraints(prefix string, value any) ([]string, error) {
	switch typed := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(typed))
		for key := range typed {
			if key == "and" || key == "or" {
				return nil, fmt.Errorf("hardware constraint group %#q cannot be safely overridden", key)
			}

			keys = append(keys, key)
		}

		sort.Strings(keys)

		var constraints []string

		for _, key := range keys {
			nextPrefix := key
			if prefix != "" {
				nextPrefix = prefix + "." + key
			}

			child, err := flattenHardwareConstraints(nextPrefix, typed[key])
			if err != nil {
				return nil, err
			}

			constraints = append(constraints, child...)
		}

		return constraints, nil
	case []any:
		var constraints []string

		for index, item := range typed {
			child, err := flattenHardwareConstraints(fmt.Sprintf("%s[%d]", prefix, index), item)
			if err != nil {
				return nil, err
			}

			constraints = append(constraints, child...)
		}

		return constraints, nil
	case string:
		if prefix == "" {
			return nil, errors.New("hardware constraint has no key")
		}

		return []string{prefix + " " + typed}, nil
	case float64, bool:
		if prefix == "" {
			return nil, errors.New("hardware constraint has no key")
		}

		return []string{fmt.Sprintf("%s = %v", prefix, typed)}, nil
	default:
		return nil, fmt.Errorf("unsupported hardware constraint %#q of type %T", prefix, value)
	}
}

func decodeTMTConfig(raw map[string]any) (tmtConfig, error) {
	var sourceConfig projectconfig.GitSourceConfig

	// Optional means absent, not invalid: a present-but-malformed 'source' (e.g.
	// a string instead of a table) is rejected rather than silently treated the
	// same as an omitted one.
	if rawSourceValue, hasSource := raw["source"]; hasSource {
		rawSource, ok := rawSourceValue.(map[string]any)
		if !ok {
			return tmtConfig{}, fmt.Errorf("'tmt.source' must be a table with 'git-url' and 'ref', got %T", rawSourceValue)
		}

		gitURL, _ := rawSource["git-url"].(string)
		ref, _ := rawSource["ref"].(string)
		sourceConfig = projectconfig.GitSourceConfig{GitURL: gitURL, Ref: ref}

		if err := sourceConfig.Validate("'tmt.source'"); err != nil {
			return tmtConfig{}, fmt.Errorf("validate 'tmt.source':\n%w", err)
		}
	}

	// Plan is optional: empty means tmt discovers and runs every enabled plan
	// (see tmtConfig.Plan). As with 'source' above, a present-but-malformed
	// value (not a string) is rejected rather than silently treated as absent.
	var plan string

	if rawPlanValue, hasPlan := raw["plan"]; hasPlan {
		planStr, ok := rawPlanValue.(string)
		if !ok {
			return tmtConfig{}, fmt.Errorf("'tmt.plan' must be a string, got %T", rawPlanValue)
		}

		plan = planStr
		if plan != "" && !strings.HasPrefix(plan, "/") {
			return tmtConfig{}, errors.New("'tmt.plan' must be an absolute plan name")
		}
	}

	return tmtConfig{Source: tmtSource{GitURL: sourceConfig.GitURL, Ref: sourceConfig.Ref}, Plan: plan}, nil
}

func validateTMTProvision(provision string) error {
	if provision != tmtProvisionLocal && provision != ProvisionVirtual && provision != ProvisionConnect {
		return fmt.Errorf("'--provision' must be either %q, %q, or %q",
			tmtProvisionLocal, ProvisionVirtual, ProvisionConnect)
	}

	return nil
}

func validateTMTProvisionOptions(provision string, imagePath string) error {
	if err := validateTMTProvision(provision); err != nil {
		return err
	}

	if provision != ProvisionVirtual && imagePath != "" {
		return fmt.Errorf("'--image-path' cannot be used with '--provision %s'", provision)
	}

	return nil
}

func runHostCommand(env *azldev.Env, logPath string, dir string, program string, args ...string) error {
	command := exec.CommandContext(env, program, args...)
	command.Dir = dir
	_, _, err := runCapturedTMTCommand(env, command, logPath, false)

	return err
}

func runHostCommandOutput(env *azldev.Env, logPath string, dir string, program string, args ...string) ([]byte, error) {
	command := exec.CommandContext(env, program, args...)
	command.Dir = dir
	output, _, err := runCapturedTMTCommand(env, command, logPath, true)

	return []byte(output), err
}

// runTMTCommand runs the TMT CLI with the environment produced by
// [tmtCommandEnv] layered on top of the inherited process environment. The exit
// code is absent if the process did not start or was terminated by a signal.
func runTMTCommand(
	env *azldev.Env, logPath string, dir string, pluginDir string, tmtProgramPath string,
	provision string, runRoot string, args ...string,
) (*int, error) {
	command := exec.CommandContext(env, tmtProgramPath, args...)
	command.Dir = dir

	if runRoot != "" && !env.DryRun() {
		if err := validateRemoteTMTRunDir(runRoot); err != nil {
			return nil, err
		}
	}

	command.Env = append(os.Environ(), tmtCommandEnv(env, pluginDir, provision, runRoot)...)
	if provision == ProvisionVirtual || provision == ProvisionConnect {
		configureRemoteTMTCommand(command, syscall.Kill)
	}

	_, exitCode, err := runCapturedTMTCommand(env, command, logPath, false)

	return exitCode, err
}

// tmtCommandEnv returns the environment variables azldev adds on top of the
// inherited process environment when invoking TMT.
func tmtCommandEnv(env *azldev.Env, pluginDir string, provision string, runRoot string) []string {
	var vars []string

	if pluginDir != "" {
		if inherited := env.OSEnv().Getenv("TMT_PLUGINS"); inherited != "" {
			pluginDir += string(os.PathListSeparator) + inherited
		}

		vars = append(vars, "TMT_PLUGINS="+pluginDir)
	}

	// Give cloud-init a longer, but bounded, time to make the guest reachable.
	// Respect an explicit user setting for unusually fast or slow hosts.
	if env.OSEnv().Getenv("TMT_BOOT_TIMEOUT") == "" {
		vars = append(vars, "TMT_BOOT_TIMEOUT=300")
	}

	// The local provisioner executes the plan on this machine, which TMT
	// refuses to do without an explicit acknowledgement.
	if provision == tmtProvisionLocal {
		vars = append(vars, "TMT_FEELING_SAFE=1")
	}

	if runRoot != "" {
		vars = append(vars, "TMPDIR="+filepath.Join(runRoot, tmtRunTempDir))
		if provision == ProvisionConnect {
			vars = append(vars, "AZLDEV_TMT_CONNECT_RUN_ROOT="+runRoot)
		} else {
			vars = append(vars, "AZLDEV_TMT_CONNECT_RUN_ROOT=")
		}
	}

	return vars
}

// writeTestcloudPlugin installs a tiny TMT plugin which adds a cloud-init
// workaround before testcloud's readiness check. Azure Linux VM images can run
// firewalld with no default allowance for SSH or session-mode HTTP readiness.
func writeTestcloudPlugin(env *azldev.Env, pluginDir string) error {
	workarounds := []string{
		// Fedora Podman plans use this standard test account for linger and
		// rootless-container setup. Azure Linux cloud images do not ship it.
		"id -u fedora >/dev/null 2>&1 || useradd --create-home --groups wheel fedora",
	}

	encodedWorkarounds, err := json.Marshal(workarounds)
	if err != nil {
		return fmt.Errorf("encode testcloud workarounds:\n%w", err)
	}

	plugin := fmt.Sprintf(testcloudPluginTemplate, encodedWorkarounds)

	pluginPath := filepath.Join(pluginDir, "azldev_testcloud.py")
	if err := fileutils.WriteFile(env.FS(), pluginPath, []byte(plugin), fileperms.PrivateFile); err != nil {
		return fmt.Errorf("write testcloud plugin:\n%w", err)
	}

	return nil
}
