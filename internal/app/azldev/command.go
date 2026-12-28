// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package azldev

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"

	"github.com/charmbracelet/x/term"
	"github.com/mattn/go-isatty"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/reflectable"
	"github.com/spf13/cobra"
)

const (
	// CommandAnnotationRootOK is a [cobra.Command.Annotations] key used to indicate that a command
	// is allowed to be run as root.
	CommandAnnotationRootOK = "rootOK"
	// CommandAnnotationPermissiveConfig is a [cobra.Command.Annotations] key used to indicate that
	// project configuration must be loaded permissively before running a command.
	CommandAnnotationPermissiveConfig = "azldev.config.permissive"
)

const (
	// CommandGroupMeta represents the command group for meta commands like help, completion, and version.
	CommandGroupMeta = "meta"
	// CommandGroupPrimary represents the command group for primary application commands.
	CommandGroupPrimary = "primary"
)

// Error to return when a command is invoked with invalid usage.
var ErrInvalidUsage = errors.New("invalid usage")

// CmdAnnotationMCPFuncType is the [cobra.Command] annotation key used to indicate that a command
// should be enabled in MCP server mode. The value associated with the key is ignored.
const CmdAnnotationMCPEnabled = "azldev.mcp.enabled"

// CmdAnnotationMCPReadOnly is the [cobra.Command] annotation key used to indicate that a command,
// when exposed as an MCP tool, is read-only (does not mutate any state). MCP clients may use this
// hint to auto-approve the tool. The value associated with the key is ignored.
const CmdAnnotationMCPReadOnly = "azldev.mcp.readonly"

// CmdAnnotationMarkdownDocsExcluded prevents a command from appearing in generated Markdown
// reference documentation, including when hidden commands are requested.
const CmdAnnotationMarkdownDocsExcluded = "azldev.docs.markdown-excluded"

// cmdMCPAnnotationValue is the placeholder value stored for MCP command annotations; only the
// presence of the key matters.
const cmdMCPAnnotationValue = "true"

type (
	cobraRunFuncType = func(command *cobra.Command, args []string) error

	// Type of a function for use with [RunFunc] and siblings.
	//
	// The returned (result, error) pair is **not** mutually exclusive: an inner
	// func may return a non-nil result *alongside* a non-nil error to surface
	// partial output (e.g. per-item results for a batch where some items
	// failed). When both are non-nil, the [RunFunc] wrapper reports the result
	// to the user before propagating the error, so the process still exits
	// non-zero but the user can still see what succeeded. Inner funcs that
	// have nothing meaningful to report on the error path should return a nil
	// result.
	CmdFuncType = func(env *Env) (interface{}, error)

	// Type of a function for use with [RunFuncWithExtraArgs] and siblings.
	//
	// See [CmdFuncType] for the partial-results-on-error contract; it applies
	// identically here.
	CmdWithExtraArgsFuncType = func(env *Env, extraArgs []string) (interface{}, error)
)

// Returns a function usable by an azldev command as a [cobra.Command] 'RunE' function. Rejects all
// positional arguments, retrieves the [Env], invokes the provided inner function with the
// right context objects, and then provides standard result reporting for the opaque result value
// returned by the inner function. Fails early if no project/configuration was loaded.
//
// If the inner function returns a non-nil result alongside a non-nil error, the result is
// reported to the user before the error is propagated, so callers see the partial output and
// the command still exits non-zero. See [CmdFuncType] for details.
func RunFunc(innerFunc CmdFuncType) cobraRunFuncType {
	return runFuncInternal(func(env *Env, extraArgs []string) (interface{}, error) {
		if len(extraArgs) > 0 {
			return nil, fmt.Errorf("unexpected arguments: %v", extraArgs)
		}

		return innerFunc(env)
	}, true)
}

// Returns a function usable by an azldev command as a [cobra.Command] 'RunE' function. Rejects all
// positional arguments, retrieves the [Env], invokes the provided inner function with the
// right context objects, and then provides standard result reporting for the opaque result value
// returned by the inner function. Does *not* require valid project/configuration to have been
// loaded.
//
// Reports partial results on error in the same way as [RunFunc]; see [CmdFuncType] for details.
func RunFuncWithoutRequiredConfig(innerFunc CmdFuncType) cobraRunFuncType {
	return runFuncInternal(func(env *Env, extraArgs []string) (interface{}, error) {
		if len(extraArgs) > 0 {
			return nil, fmt.Errorf("unexpected arguments: %v", extraArgs)
		}

		return innerFunc(env)
	}, false)
}

// Returns a function usable by an azldev command as a `cobra.Command` 'RunE' function.
// Retrieves the `Env`, invokes the provided inner function with the right context
// objects and positional arguments, and then provides standard result reporting for
// the opaque result value returned by the inner function. Fails early if no
// project/configuration was loaded.
//
// Reports partial results on error in the same way as [RunFunc]; see
// [CmdWithExtraArgsFuncType] for details.
func RunFuncWithExtraArgs(innerFunc CmdWithExtraArgsFuncType) cobraRunFuncType {
	return runFuncInternal(innerFunc, true)
}

// Returns a function usable by an azldev command as a [cobra.Command] 'RunE' function.
// Retrieves the [Env], invokes the provided inner function with the right context
// objects and positional arguments, and then provides standard result reporting for
// the opaque result value returned by the inner function. Does *not* require valid
// project/configuration to have been loaded.
//
// Reports partial results on error in the same way as [RunFunc]; see
// [CmdWithExtraArgsFuncType] for details.
func RunFuncWithoutRequiredConfigWithExtraArgs(innerFunc CmdWithExtraArgsFuncType) cobraRunFuncType {
	return runFuncInternal(innerFunc, false)
}

func runFuncInternal(innerFunc CmdWithExtraArgsFuncType, requireConfig bool) cobraRunFuncType {
	return func(command *cobra.Command, args []string) error {
		// If we got down here, then make sure we don't display usage unless we are certain
		// it's a usage error.
		command.SilenceUsage = true

		env, err := GetEnvFromCommand(command)
		if err != nil {
			return err
		}

		if requireConfig && (env.Config() == nil || env.ProjectDir() == "") {
			env.AddFixSuggestion(
				"Please either use the -C option to specify a path to the root directory " +
					"of your Azure Linux project/repo, or else run this tool from within a directory " +
					"tree that contains an 'azldev.toml' file at its root. " +
					"Most commands will not function correctly without a valid configuration.",
			)

			return errors.New(
				"a valid project and configuration are required to execute this command")
		}

		results, err := innerFunc(env, args)
		if err != nil {
			// If it was a more complicated usage error not caught by cobra, then re-enable auto-usage
			// display.
			if errors.Is(err, ErrInvalidUsage) {
				command.SilenceUsage = false
			}

			// Inner funcs may return partial results alongside an error
			// (e.g. some items succeeded, some failed). Render what we have
			// before propagating so callers see the partial output and the
			// process still exits non-zero.
			if results != nil && !isNilValue(results) {
				if reportErr := reportResults(env, results); reportErr != nil {
					return errors.Join(err, reportErr)
				}
			}

			return err
		}

		return reportResults(env, results)
	}
}

// isNilValue returns true if the interface holds a typed nil (e.g. a nil
// slice, map, or pointer). reportResults' reflectable path panics on typed
// nils, so we guard partial-result rendering against them.
func isNilValue(v interface{}) bool {
	if v == nil {
		return true
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() { //nolint:exhaustive // only nilable kinds matter; others fall through to false
	case reflect.Chan, reflect.Func, reflect.Map, reflect.Pointer, reflect.Slice, reflect.Interface:
		return rv.IsNil()
	default:
		return false
	}
}

// Helper to retrieve the [Env] from the context of a [cobra.Command].
func GetEnvFromCommand(cmd *cobra.Command) (*Env, error) {
	ctx := cmd.Context()
	if ctx == nil {
		return nil, errors.New("unexpected: nil context")
	}

	env, ok := ctx.(*Env)
	if !ok {
		return nil, errors.New("unexpected: incorrect context type")
	}

	return env, nil
}

// ExportAsMCPTool updates the provided command (and all descendant commands),
// opting it into being advertised as a tool in MCP server mode. Use it for commands
// that can write, but only ever to a caller-provided output path (e.g. 'docs markdown',
// 'component diff-sources --output-file'); use [ExportAsReadOnlyMCPTool] for commands
// that never modify their environment so clients can auto-approve them.
func ExportAsMCPTool(cmd *cobra.Command) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}

	// The value doesn't matter.
	cmd.Annotations[CmdAnnotationMCPEnabled] = cmdMCPAnnotationValue

	// If the command has subcommands, then recursively opt them in as well.
	for _, subCmd := range cmd.Commands() {
		ExportAsMCPTool(subCmd)
	}
}

// ExportAsReadOnlyMCPTool is like [ExportAsMCPTool], but additionally marks the command (and all
// descendant commands) as read-only -- it does not modify its environment -- so that MCP clients
// can advertise and auto-approve them as non-mutating tools.
func ExportAsReadOnlyMCPTool(cmd *cobra.Command) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}

	// The values don't matter.
	cmd.Annotations[CmdAnnotationMCPEnabled] = cmdMCPAnnotationValue
	cmd.Annotations[CmdAnnotationMCPReadOnly] = cmdMCPAnnotationValue

	// If the command has subcommands, then recursively opt them in as well.
	for _, subCmd := range cmd.Commands() {
		ExportAsReadOnlyMCPTool(subCmd)
	}
}

// ExcludeFromMarkdownDocs prevents cmd from appearing in generated Markdown reference
// documentation while leaving it registered for compatibility.
func ExcludeFromMarkdownDocs(cmd *cobra.Command) {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}

	cmd.Annotations[CmdAnnotationMarkdownDocsExcluded] = "true"
}

// Displays the results of a command in the appropriate format to stdout.
func reportResults(env *Env, results interface{}) error {
	switch env.defaultReportFormat {
	case ReportFormatMarkdown:
		return reportResultsViaReflectable(env, results, reflectable.FormatMarkdown)
	case ReportFormatCSV:
		return reportResultsViaReflectable(env, results, reflectable.FormatCSV)
	case ReportFormatJSON:
		return reportResultsAsJSON(env, results)
	case ReportFormatTable:
		fallthrough
	default:
		return reportResultsViaReflectable(env, results, reflectable.FormatTable)
	}
}

func reportResultsViaReflectable(env *Env, results interface{}, format reflectable.Format) (err error) {
	// Don't bother formatting well-known simple values that aren't meaningful to humans.
	if results == nil || results == true || results == false {
		return nil
	}

	options := createReflectableOptions(env, format)

	formatted, err := reflectable.FormatValue(options, results)
	if err != nil {
		return fmt.Errorf("failed to format results:\n%w", err)
	}

	// Only write to stdout if we have something to write. This avoids an unnecessary
	// bare newline being printed when there are no results to report.
	if formatted != "" {
		fmt.Fprintf(env.ReportFile(), "%s\n", formatted)
	}

	return nil
}

// createReflectableOptions computes the set of options that we should use for formatting.
func createReflectableOptions(env *Env, format reflectable.Format) *reflectable.Options {
	options := reflectable.NewOptions().WithFormat(format)
	tty := isatty.IsTerminal(os.Stdout.Fd())
	color := false

	// Figure out if we should ask reflectable to use color.
	switch env.ColorMode() {
	case ColorModeAlways:
		color = true
	case ColorModeNever:
		break
	case ColorModeAuto:
		fallthrough
	default:
		color = tty
	}

	options = options.WithColor(color)

	// If we know that stdout is a terminal, then try to auto-fit within the terminal
	// width. In all other cases, don't constrain the table width.
	if tty {
		terminalWidth, _, _ := term.GetSize(os.Stdout.Fd())
		if terminalWidth != 0 {
			options = options.WithMaxTableWidth(terminalWidth)
		}
	}

	return options
}

// Displays the results of a command to stdout in JSON format.
func reportResultsAsJSON(env *Env, results interface{}) error {
	// Mirror reportResultsViaReflectable: a nil/bool sentinel means "nothing
	// to report" (e.g. a command that already rendered its own output and
	// returns true to suppress the framework's). Without this guard such a
	// value would marshal to a literal `true`/`false`/`null`.
	if results == nil || results == true || results == false {
		return nil
	}

	// Normalize a typed-nil slice/map to an empty one so it marshals as `[]`
	// or `{}` rather than `null`. This keeps JSON output friendly for
	// downstream pipelines (e.g., `jq '.[]'` and `jq 'keys'` work whether or
	// not there are results).
	value := reflect.ValueOf(results)
	if value.IsValid() && value.Kind() == reflect.Slice && value.IsNil() {
		results = reflect.MakeSlice(value.Type(), 0, 0).Interface()
	}

	if value.IsValid() && value.Kind() == reflect.Map && value.IsNil() {
		results = reflect.MakeMap(value.Type()).Interface()
	}

	jsonBytes, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal command results to JSON:\n%w", err)
	}

	if len(jsonBytes) > 0 {
		count, err := fmt.Fprintf(env.ReportFile(), "%s\n", jsonBytes)
		if err == nil && count != len(jsonBytes)+1 {
			err = io.ErrShortWrite
		}

		if err != nil {
			return fmt.Errorf("failed to write JSON command results:\n%w", err)
		}
	}

	return nil
}
