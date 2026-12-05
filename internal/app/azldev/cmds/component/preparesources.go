// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/spf13/cobra"
)

type PrepareSourcesOptions struct {
	componentCommandOptions
	ComponentFilter components.ComponentFilter

	OutputDir      string
	SkipOverlays   bool
	WithoutGitRepo bool
	RPMDevBumpspec bool
	Force          bool
	AllowNoHashes  bool
	SkipSources    bool
}

func prepareOnAppInit(_ *azldev.App, sourceCmd *cobra.Command) {
	sourceCmd.AddCommand(NewPrepareSourcesCmd())
}

func NewPrepareSourcesCmd() *cobra.Command {
	var options PrepareSourcesOptions

	var cmd *cobra.Command

	cmd = &cobra.Command{
		Use:     "prepare-sources",
		Aliases: []string{"prep-sources"},
		Short:   "Prepare buildable sources for components",
		Long: `Prepare buildable sources for a component by fetching the upstream spec and
source files, then applying any configured overlays.

The result is a directory containing the spec file and all sources, ready
for inspection or manual building. This is useful for verifying that
overlays apply cleanly before running a full build.

Only one component may be selected at a time.
For lockless components, render-style preparation writes directly to '--output-dir'
and preserves fetched upstream Git metadata. Nonempty output requires '--force'.
Current TOML and file inputs use the working tree, including modified and untracked
files. Release/changelog baselines use only committed component dist-git files;
uncommitted edits in that existing dist-git directory are ignored.
It downloads/generates source payloads before inline macro definitions and configured
overlays. Overlay edits to tracked upstream files are then amended into the upstream
HEAD commit, keeping its committer and date, before the changelog and Release are
prepared from the post-overlay spec. The original upstream HEAD is then restored and
the overlay and release/changelog edits to tracked files are committed as a new
"azldev prepare-sources" commit. Lockless specs contain %define entries, not a separate macros file,
load directive, or Source9999 entry. Archive overlays run before spec and loose-file overlays. It does not
compare rendered output, apply a final render release bump, or commit changes.
Render history comes from 'project.rendered-specs-dir'/<lowercase-first-letter>/<component>,
independently of '--output-dir'. No synthetic history is generated.
'--without-git' removes fetched Git metadata after successful preparation.
It honors '--skip-overlays', '--skip-sources', and '--allow-no-hashes'.
Use 'azldev component dist-git-repo' to extract committed rendered history.`,
		Example: `  # Prepare sources for a component
  azldev component prep-sources -p curl -o ./build/work/scratch/curl --force

  # Prepare without applying overlays (raw upstream sources)
  azldev component prep-sources -p curl -o ./build/work/scratch/curl --skip-overlays --force`,
		RunE: azldev.RunFuncWithExtraArgs(func(env *azldev.Env, args []string) (interface{}, error) {
			options.ComponentFilter.ComponentNamePatterns = append(args, options.ComponentFilter.ComponentNamePatterns...)
			options.SpecEditor = specEditorFromCommand(cmd)

			return nil, PrepareComponentSources(env, &options)
		}),
		ValidArgsFunction: components.GenerateComponentNameCompletions,
		Annotations: map[string]string{
			azldev.CommandAnnotationRootOK: "true",
		},
	}

	addComponentFilterOptions(cmd, &options.ComponentFilter)

	cmd.Flags().StringVarP(&options.OutputDir, "output-dir", "o", "", "output directory")
	_ = cmd.MarkFlagRequired("output-dir")
	_ = cmd.MarkFlagDirname("output-dir")

	cmd.Flags().BoolVar(&options.SkipOverlays, "skip-overlays", false, "skip applying overlays to prepared sources")
	cmd.Flags().BoolVar(&options.WithoutGitRepo, "without-git", false,
		"Exclude Git metadata from prepared output (locked components also skip synthetic dist-git creation)")
	addRPMDevBumpspecFlag(cmd, &options.RPMDevBumpspec)

	cmd.Flags().BoolVar(&options.Force, "force", false, "delete and recreate the output directory if it already exists")
	cmd.Flags().BoolVar(&options.AllowNoHashes, "allow-no-hashes", false,
		"compute missing hashes by downloading source files from their origin")
	cmd.Flags().BoolVar(&options.SkipSources, "skip-sources", false,
		"skip downloading fetched sources when preparing the package (useful to extract "+
			"dist-git metadata when source files are not needed)")

	return cmd
}

func PrepareComponentSources(env *azldev.Env, options *PrepareSourcesOptions) error {
	var comps *components.ComponentSet

	resolver := components.NewResolver(env)

	comps, err := resolver.FindComponents(&options.ComponentFilter)
	if err != nil {
		return fmt.Errorf("failed to resolve components:\n%w", err)
	}

	if comps.Len() == 0 {
		return errors.New("no components were selected; " +
			"please use command-line options to indicate which components you would like to build",
		)
	}

	if comps.Len() != 1 {
		return fmt.Errorf("expected exactly one component, got %d", comps.Len())
	}

	component := comps.Components()[0]

	withoutLockfile := env.ComponentWithoutLockfile(component.GetName())
	if err := validatePrepareSourcesOptions(options, withoutLockfile); err != nil {
		return err
	}

	if withoutLockfile {
		return prepareLocklessSources(env, component, options)
	}

	event := env.StartEvent("Preparing sources", "component", component.GetName(), "outputDir", options.OutputDir)
	defer event.End()

	var sourceManager sourceproviders.SourceManager

	// Resolve the effective distro for this component before creating the source manager.
	distro, err := sourceproviders.ResolveDistro(env, component)
	if err != nil {
		return fmt.Errorf("failed to resolve distro for component %#q:\n%w", component.GetName(), err)
	}

	// Create source manager to handle all source fetching, both local and upstream.
	sourceManager, err = sourceproviders.NewSourceManager(env.WithMockRootComponents(component.GetName()), distro)
	if err != nil {
		return fmt.Errorf("failed to create source manager:\n%w", err)
	}

	// Pre-flight check: detect non-empty output directory before any work.
	if err := CheckOutputDir(env, options); err != nil {
		return err
	}

	if options.SkipOverlays && !options.WithoutGitRepo {
		slog.Warn("dist-git flow has no effect when '--skip-overlays' is set; " +
			"synthetic history requires overlays to be applied")
	}

	preparerOpts := buildPreparerOptions(env, distro, options, component.GetName())

	preparer, err := newComponentSourcePreparer(env, component, sourceManager, nil, append(
		preparerOpts,
		sources.WithSpecEditor(options.specEditorMode()),
	)...)
	if err != nil {
		return fmt.Errorf("failed to create source preparer:\n%w", err)
	}

	err = preparer.PrepareSources(env, component, options.OutputDir, !options.SkipOverlays)
	if err != nil {
		return fmt.Errorf("failed to prepare sources for component %q:\n%w", component.GetName(), err)
	}

	return nil
}

// buildPreparerOptions assembles [sources.PreparerOption] values based on the resolved
// distro and command-line options.
func buildPreparerOptions(
	env *azldev.Env,
	distro sourceproviders.ResolvedDistro,
	options *PrepareSourcesOptions,
	componentName string,
) []sources.PreparerOption {
	var opts []sources.PreparerOption

	if !options.WithoutGitRepo && !options.SkipOverlays {
		opts = append(opts, gitRepoPreparerOptions(env, distro, componentName)...)
	}

	if options.RPMDevBumpspec {
		opts = append(opts, sources.WithRPMDevBumpspec(env, env.WorkDir(), ""))
	}

	opts = append(opts,
		sources.WithUpstreamProvenance(sources.FedoraDistTag(distro.Ref.Name, distro.Version.ReleaseVer)))

	if options.AllowNoHashes {
		opts = append(opts, sources.WithAllowNoHashes())
	}

	if options.SkipSources {
		opts = append(opts, sources.WithSkipLookaside())
	}

	return opts
}

func validatePrepareSourcesOptions(options *PrepareSourcesOptions, withoutLockfile bool) error {
	if !options.RPMDevBumpspec {
		return nil
	}

	if options.WithoutGitRepo && !withoutLockfile {
		return errors.New("'--rpmdev-bumpspec' cannot be used with '--without-git'")
	}

	if options.SkipOverlays {
		return errors.New("'--rpmdev-bumpspec' cannot be used with '--skip-overlays'")
	}

	return nil
}

func addRPMDevBumpspecFlag(cmd *cobra.Command, value *bool) {
	cmd.Flags().BoolVar(value, "rpmdev-bumpspec", false,
		"Use rpmdev-bumpspec instead of the legacy static release calculation")
}

// CheckOutputDir verifies the output directory state before source preparation.
// If the directory exists and is non-empty, it either removes it (when Force is set)
// or returns an actionable error suggesting --force.
func CheckOutputDir(env *azldev.Env, options *PrepareSourcesOptions) error {
	dirExists, err := fileutils.DirExists(env.FS(), options.OutputDir)
	if err != nil {
		return fmt.Errorf("failed to check output directory %#q:\n%w", options.OutputDir, err)
	}

	if !dirExists {
		return nil
	}

	empty, err := fileutils.IsDirEmpty(env.FS(), options.OutputDir)
	if err != nil {
		return fmt.Errorf("failed to check if output directory %#q is empty:\n%w", options.OutputDir, err)
	}

	if empty {
		return nil
	}

	if options.Force {
		if err := env.FS().RemoveAll(options.OutputDir); err != nil {
			return fmt.Errorf("failed to clean output directory %#q:\n%w", options.OutputDir, err)
		}

		return nil
	}

	return fmt.Errorf(
		"output directory %#q already exists and is not empty;\n"+
			"use --force to delete and recreate it",
		options.OutputDir)
}
