// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package projectconfig

import (
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/pelletier/go-toml/v2"
)

var (
	// ErrDuplicateComponentGroups is returned when duplicate conflicting component group definitions are found.
	ErrDuplicateComponentGroups = errors.New("duplicate component group")
	// ErrDuplicateImages is returned when duplicate conflicting image definitions are found.
	ErrDuplicateImages = errors.New("duplicate image")
	// ErrDuplicatePackageGroups is returned when duplicate conflicting package group definitions are found.
	ErrDuplicatePackageGroups = errors.New("duplicate package group")
	// ErrCircularInclude is returned when a config file include chain forms a cycle.
	ErrCircularInclude = errors.New("circular include detected")
)

// loadOptions carries the load-time modes that change how configuration files are
// parsed, merged, and validated.
type loadOptions struct {
	// permissiveConfigParsing ignores unknown fields and downgrades validation
	// failures to warnings.
	permissiveConfigParsing bool

	// withoutLockfile selects lock-file-free mode, where component definitions are
	// merged with override semantics and validated only once fully assembled.
	withoutLockfile    bool
	locklessComponents map[string]bool
}

func (options loadOptions) componentWithoutLockfile(name string) bool {
	return options.withoutLockfile || options.locklessComponents[name]
}

// Loads and resolves the project configuration files located at the given path. Referenced include files
// are recursively loaded and appropriately merged. If multiple file paths are provided, they are each
// fully loaded and merged in specified order, with later files overriding earlier ones.
func loadAndResolveProjectConfig(
	fs opctx.FS, options loadOptions, configFilePaths ...string,
) (*ProjectConfig, error) {
	defaultConfig := NewProjectConfig()
	defaultConfig.LocklessComponents = options.locklessComponents
	resolvedCfg := &defaultConfig

	var testUpdates []componentTestsUpdate

	for _, configFilePath := range configFilePaths {
		// Load the project config file and all transitive includes.
		loadedCfgs, err := loadProjectConfigWithIncludes(fs, configFilePath, options, nil)
		if err != nil {
			return nil, err
		}

		for _, loadedCfg := range loadedCfgs {
			config, fragments := splitTMTOptIns(loadedCfg)
			for _, fragment := range fragments {
				fragment.isOptIn = true
				testUpdates = append(testUpdates, fragment)
			}

			for name, component := range config.Components {
				if component.Tests != nil {
					testUpdates = append(testUpdates, componentTestsUpdate{
						name: name, tests: component.Tests,
					})
				}
			}

			if err := mergeConfigFile(resolvedCfg, config, options); err != nil {
				return nil, err
			}
		}
	}

	specComponentNames, err := findSpecComponentNames(fs, resolvedCfg.ComponentGroups)
	if err != nil {
		return nil, err
	}

	if err := replayComponentTests(resolvedCfg, testUpdates, specComponentNames); err != nil {
		return nil, err
	}

	for componentName, component := range resolvedCfg.Components {
		component.resolveLocalCustomScriptPaths()
		resolvedCfg.Components[componentName] = component
	}

	err = resolvedCfg.validateWithSpecComponents(options.withoutLockfile, specComponentNames)
	if err != nil {
		if options.permissiveConfigParsing {
			slog.Warn(
				"Project config validation failed; continuing due to '--permissive-config'",
				"configFiles", configFilePaths,
				"error", err,
			)
		} else {
			return nil, err
		}
	}

	return resolvedCfg, nil
}

func replayComponentTests(
	resolvedCfg *ProjectConfig, testUpdates []componentTestsUpdate, specComponentNames map[string]struct{},
) error {
	resetTests := make(map[string]struct{})
	for _, update := range testUpdates {
		if _, reset := resetTests[update.name]; reset {
			continue
		}

		component, ok := resolvedCfg.Components[update.name]
		if ok {
			component.Tests = nil
			resolvedCfg.Components[update.name] = component
		}

		resetTests[update.name] = struct{}{}
	}

	for _, update := range testUpdates {
		component, ok := resolvedCfg.Components[update.name]
		if !ok {
			if update.isOptIn {
				if _, discovered := specComponentNames[update.name]; !discovered {
					return fmt.Errorf("%w: TMT opt-in for %q in %s", ErrUndefinedComponent, update.name, update.path)
				}

				component = ComponentConfig{Name: update.name}
			} else {
				continue
			}
		}

		component.Tests = mergeComponentTests(component.Tests, update.tests)
		resolvedCfg.Components[update.name] = component
	}

	return nil
}

func findSpecComponentNames(fs opctx.FS, groups map[string]ComponentGroupConfig) (map[string]struct{}, error) {
	names := make(map[string]struct{})

	for _, group := range groups {
		for _, pattern := range group.SpecPathPatterns {
			matches, err := fileutils.Glob(fs, pattern, doublestar.WithFilesOnly())
			if err != nil {
				return nil, fmt.Errorf("failed to expand spec pattern %#q:\n%w", pattern, err)
			}

			for _, match := range matches {
				excluded := false

				for _, excludePattern := range group.ExcludedPathPatterns {
					matchesExclude, err := doublestar.PathMatch(excludePattern, match)
					if err != nil {
						return nil, fmt.Errorf("failed to compare %#q against exclude pattern %#q:\n%w", match, excludePattern, err)
					}

					if matchesExclude {
						excluded = true

						break
					}
				}

				if excluded {
					continue
				}

				filename := path.Base(match)
				names[strings.TrimSuffix(filename, filepath.Ext(filename))] = struct{}{}
			}
		}
	}

	return names, nil
}

type componentTestsUpdate struct {
	name, path string
	tests      *ComponentTestsConfig
	isOptIn    bool
}

func splitTMTOptIns(cfg *ConfigFile) (*ConfigFile, []componentTestsUpdate) {
	if !strings.HasSuffix(cfg.sourcePath, ".tests.toml") {
		return cfg, nil
	}

	filtered := *cfg
	filtered.Components = maps.Clone(cfg.Components)

	var optIns []componentTestsUpdate

	for name, component := range cfg.Components {
		tests := component.Tests

		component.Tests = nil
		if tests != nil && tests.Tmt != nil && reflect.ValueOf(component).IsZero() {
			optIns = append(optIns, componentTestsUpdate{name: name, path: cfg.sourcePath, tests: tests})
			delete(filtered.Components, name)
		}
	}

	return &filtered, optIns
}

func mergeConfigFile(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile, options loadOptions) error {
	if loadedCfg.Project != nil {
		err := resolvedCfg.Project.MergeUpdatesFrom(loadedCfg.Project.WithAbsolutePaths(loadedCfg.dir))
		if err != nil {
			return err
		}
	}

	if err := mergeDistros(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeComponentGroups(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeComponents(resolvedCfg, loadedCfg, options); err != nil {
		return err
	}

	if err := mergeImages(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeTools(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeDefaultComponentConfig(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeDefaultPackageConfig(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergePackageGroups(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeTests(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	mergeTmt(resolvedCfg, loadedCfg)

	if err := mergeTestGroups(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeSKUConfig(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	if err := mergeResources(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	return nil
}

func mergeSKUConfig(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	if err := mergeSKUGroups(resolvedCfg, loadedCfg); err != nil {
		return err
	}

	return mergeVMSKUs(resolvedCfg, loadedCfg)
}

// mergeResources merges the [ResourcesConfig] from a loaded config file into the resolved
// config. Map-keyed entries (e.g., rpm-repos by name) are overlaid: a duplicate name in
// a later-loaded file replaces the earlier definition (matching the policy applied to
// other top-level resource collections).
func mergeResources(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	if loadedCfg.Resources == nil {
		return nil
	}

	resolved := loadedCfg.Resources.WithAbsolutePaths(loadedCfg.dir)
	resolvedCfg.Resources.MergeUpdatesFrom(resolved)

	return nil
}

// mergeDistros merges distro definitions from a loaded config file into the
// resolved config. Distros support additive merging: if a distro already exists,
// its fields are updated from the new definition.
func mergeDistros(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for distroName, distro := range loadedCfg.Distros {
		resolvedDistro := distro.WithResolvedConfigs()
		resolvedDistro = resolvedDistro.WithAbsolutePaths(loadedCfg.dir)

		if existing, ok := resolvedCfg.Distros[distroName]; ok {
			err := existing.MergeUpdatesFrom(&resolvedDistro)
			if err != nil {
				return fmt.Errorf("failed to merge distro %#q:\n%w", distroName, err)
			}

			resolvedCfg.Distros[distroName] = existing
		} else {
			resolvedCfg.Distros[distroName] = resolvedDistro
		}
	}

	return nil
}

// mergeComponentGroups merges component group definitions from a loaded config
// file into the resolved config. Duplicate group names are not allowed. For each
// group, the reverse index ([ProjectConfig.GroupsByComponent]) is also updated.
func mergeComponentGroups(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for groupName, group := range loadedCfg.ComponentGroups {
		if _, ok := resolvedCfg.ComponentGroups[groupName]; ok {
			return fmt.Errorf("%w: %s", ErrDuplicateComponentGroups, groupName)
		}

		resolvedCfg.ComponentGroups[groupName] = group.WithAbsolutePaths(loadedCfg.dir)

		// Keep a mapping from component names to component groups so
		// we can easily find all groups that a given component is a member of.
		for _, member := range group.Components {
			resolvedCfg.GroupsByComponent[member] = append(
				resolvedCfg.GroupsByComponent[member], groupName)
		}
	}

	return nil
}

// mergeComponents merges component definitions from a loaded config file into the
// resolved config, using the merge semantics selected by the load mode.
func mergeComponents(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile, options loadOptions) error {
	if options.withoutLockfile {
		return mergeComponentsWithOverride(resolvedCfg, loadedCfg)
	}

	locked, lockless := *loadedCfg, *loadedCfg
	locked.Components = make(map[string]ComponentConfig)

	lockless.Components = make(map[string]ComponentConfig)
	for name, component := range loadedCfg.Components {
		if options.componentWithoutLockfile(name) {
			lockless.Components[name] = component
		} else {
			locked.Components[name] = component
		}
	}

	if err := mergeComponentsAdditively(resolvedCfg, &locked); err != nil {
		return err
	}

	return mergeComponentsWithOverride(resolvedCfg, &lockless)
}

// mergeComponentsAdditively merges component definitions from a loaded config file
// into the resolved config. Components support additive merging: if a component
// already exists, its fields are updated from the new definition.
func mergeComponentsAdditively(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for componentName, component := range loadedCfg.Components {
		// Fill out fields not explicitly serialized.
		component.Name = componentName
		component.SourceConfigFile = loadedCfg

		resolved := component.WithAbsolutePaths(loadedCfg.dir)
		for i := range resolved.OverlayFiles {
			resolved.OverlayFiles[i] = makeAbsolute(loadedCfg.dir, resolved.OverlayFiles[i])
		}

		if existing, ok := resolvedCfg.Components[componentName]; ok {
			err := existing.MergeUpdatesFrom(resolved)
			if err != nil {
				return fmt.Errorf("failed to merge component %#q:\n%w", componentName, err)
			}

			// Preserve the latest source config file reference.
			existing.SourceConfigFile = loadedCfg
			resolvedCfg.Components[componentName] = existing
		} else {
			resolvedCfg.Components[componentName] = *resolved
		}
	}

	return nil
}

// mergeComponentsWithOverride merges component definitions from a loaded config
// file into the resolved config so that later definitions override fields from
// earlier files. Lock-file-free mode relies on this so that a generated
// upstream-commit config can replace a component's configured commit pin.
func mergeComponentsWithOverride(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for componentName, component := range loadedCfg.Components {
		// Fill out fields not explicitly serialized.
		component.Name = componentName
		component.SourceConfigFile = loadedCfg

		// Track commit provenance separately from the component's primary TOML.
		// Synthetic history must follow the file that actually changed the pin,
		// even when another partial component definition is merged later.
		if component.Spec.UpstreamCommit != "" {
			component.upstreamCommitConfigFile = loadedCfg
		}

		resolvedComponent := component.WithAbsolutePaths(loadedCfg.dir)
		if existing, ok := resolvedCfg.Components[componentName]; ok {
			if err := existing.MergeOverridesFrom(resolvedComponent); err != nil {
				return fmt.Errorf("failed to merge component %#q:\n%w", componentName, err)
			}

			resolvedCfg.Components[componentName] = existing
		} else {
			resolvedCfg.Components[componentName] = *resolvedComponent
		}
	}

	return nil
}

// mergeImages merges image definitions from a loaded config file into the
// resolved config. Duplicate image names are not allowed.
func mergeImages(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for imageName, image := range loadedCfg.Images {
		if _, ok := resolvedCfg.Images[imageName]; ok {
			return fmt.Errorf("%w: %s", ErrDuplicateImages, imageName)
		}

		// Fill out fields not explicitly serialized.
		image.Name = imageName
		image.SourceConfigFile = loadedCfg

		resolvedCfg.Images[imageName] = *(image.WithAbsolutePaths(loadedCfg.dir))
	}

	return nil
}

// mergeTools merges tools configuration from a loaded config file into the
// resolved config.
func mergeTools(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	if loadedCfg.Tools != nil {
		err := resolvedCfg.Tools.MergeUpdatesFrom(loadedCfg.Tools)
		if err != nil {
			return err
		}
	}

	return nil
}

// mergeDefaultPackageConfig merges the project-level default package config from a loaded
// config file into the resolved config.
func mergeDefaultPackageConfig(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	if loadedCfg.DefaultPackageConfig != nil {
		if err := resolvedCfg.DefaultPackageConfig.MergeUpdatesFrom(loadedCfg.DefaultPackageConfig); err != nil {
			return fmt.Errorf("failed to merge project default package config:\n%w", err)
		}
	}

	return nil
}

// mergeDefaultComponentConfig merges the project-level default component config from a loaded
// config file into the resolved config.
func mergeDefaultComponentConfig(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	if loadedCfg.DefaultComponentConfig != nil {
		absConfig := loadedCfg.DefaultComponentConfig.WithAbsolutePaths(loadedCfg.dir)
		if err := resolvedCfg.DefaultComponentConfig.MergeUpdatesFrom(absConfig); err != nil {
			return fmt.Errorf("failed to merge project default component config:\n%w", err)
		}
	}

	return nil
}

// mergePackageGroups merges package group definitions from a loaded config file into
// the resolved config. Duplicate package group names are not allowed.
func mergePackageGroups(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for groupName, group := range loadedCfg.PackageGroups {
		if _, ok := resolvedCfg.PackageGroups[groupName]; ok {
			return fmt.Errorf("%w: %#q", ErrDuplicatePackageGroups, groupName)
		}

		resolvedCfg.PackageGroups[groupName] = group
	}

	return nil
}

// mergeTests merges individual test definitions from a loaded config file into the
// resolved config. Duplicate test names are not allowed.
func mergeTests(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for testName, testDef := range loadedCfg.Tests {
		if _, ok := resolvedCfg.Tests[testName]; ok {
			return fmt.Errorf("%w: test %#q", ErrDuplicateTests, testName)
		}

		resolvedCfg.Tests[testName] = testDef.WithConfigDir(loadedCfg.dir)
	}

	return nil
}

// mergeTmt appends the dist-git enabled components from a loaded config file; the
// merged list is checked for duplicates and unknown components during validation.
func mergeTmt(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) {
	if loadedCfg.Tmt == nil || loadedCfg.Tmt.DistGit == nil {
		return
	}

	if resolvedCfg.Tmt == nil {
		resolvedCfg.Tmt = &TmtDiscoveryConfig{DistGit: &TmtDistGitConfig{}}
	}

	distGit := resolvedCfg.Tmt.DistGit
	distGit.EnabledComponents = append(distGit.EnabledComponents, loadedCfg.Tmt.DistGit.EnabledComponents...)
}

// mergeTestGroups merges named test groups from a loaded config file into the
// resolved config. Duplicate group names are not allowed.
func mergeTestGroups(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for groupName, group := range loadedCfg.TestGroups {
		if _, ok := resolvedCfg.TestGroups[groupName]; ok {
			return fmt.Errorf("%w: test group %#q", ErrDuplicateTestGroups, groupName)
		}

		resolvedCfg.TestGroups[groupName] = group
	}

	return nil
}

// mergeSKUGroups merges named SKU groups from a loaded config file into the
// resolved config. Duplicate group names are not allowed.
func mergeSKUGroups(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for groupName, group := range loadedCfg.SKUGroups {
		if _, ok := resolvedCfg.SKUGroups[groupName]; ok {
			return fmt.Errorf("%w: SKU group %#q", ErrDuplicateSKUGroups, groupName)
		}

		resolvedCfg.SKUGroups[groupName] = group
	}

	return nil
}

func mergeVMSKUs(resolvedCfg *ProjectConfig, loadedCfg *ConfigFile) error {
	for vmSize, metadata := range loadedCfg.VMSKUs {
		if _, ok := resolvedCfg.VMSKUs[vmSize]; ok {
			return fmt.Errorf("%w %#q", ErrDuplicateVMSKU, vmSize)
		}

		resolvedCfg.VMSKUs[vmSize] = metadata
	}

	return nil
}

func loadProjectConfigWithIncludes(
	fs opctx.FS, filePath string, options loadOptions,
	seen map[string]bool,
) ([]*ConfigFile, error) {
	absFilePath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve absolute path for '%s':\n%w", filePath, err)
	}

	if seen == nil {
		seen = make(map[string]bool)
	}

	if seen[absFilePath] {
		return nil, fmt.Errorf(
			"%w: '%s' is included by a file that it transitively includes",
			ErrCircularInclude, absFilePath,
		)
	}

	seen[absFilePath] = true

	// Load the immediate config file.
	cfg, err := loadProjectConfigFile(fs, filePath, options)
	if err != nil {
		return nil, err
	}

	allCfgs := []*ConfigFile{cfg}

	// Iterate through specified include patterns, and load any matched includes.
	for _, includePattern := range cfg.Includes {
		absIncludePattern := makeAbsolute(cfg.dir, includePattern)

		matches, err := fileutils.Glob(fs, absIncludePattern,
			doublestar.WithFailOnIOErrors(), doublestar.WithFilesOnly(),
		)
		if err != nil {
			err = fmt.Errorf("failed to expand include pattern '%s' in config file '%s':\n%w", includePattern, filePath, err)

			return nil, err
		}

		if len(matches) == 0 && !containsPattern(includePattern) {
			err = fmt.Errorf(
				"failed to find include file '%s' referenced in config file '%s':\n%w",
				includePattern, filePath, os.ErrNotExist,
			)

			return nil, err
		}

		for _, includePath := range matches {
			absIncludePath := makeAbsolute(cfg.dir, includePath)

			includeCfgs, err := loadProjectConfigWithIncludes(
				fs, absIncludePath, options, seen,
			)
			if err != nil {
				return nil, err
			}

			allCfgs = append(allCfgs, includeCfgs...)
		}
	}

	return allCfgs, nil
}

func loadProjectConfigFile(
	fs opctx.FS, filePath string, options loadOptions,
) (*ConfigFile, error) {
	slog.Debug("Loading project config", "filePath", filePath)

	absFilePath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve absolute path for '%s':\n%w", filePath, err)
	}

	projectFile, err := fs.Open(absFilePath)
	if err != nil {
		return nil, fmt.Errorf("failed to open project config file at '%s':\n%w", absFilePath, err)
	}

	decoder := toml.NewDecoder(projectFile)

	if !options.permissiveConfigParsing {
		decoder.DisallowUnknownFields()
	}

	cfg := &ConfigFile{}

	err = decoder.Decode(&cfg)
	if err != nil {
		var stringableErr fmt.Stringer

		// See if we can convert the error to a stringable error; we've found that the stringified result has more
		// details.
		if errors.As(err, &stringableErr) {
			// Directly display error to stderr so the multi-line output is readable; otherwise, if we rely on
			// slog or propagate it back up only in an error, then the multi-line error will be squashed into a
			// single line and hard to read.
			fmt.Fprintf(os.Stderr, "Parse error: %s\n%s\n\n", filePath, stringableErr.String())

			return nil, fmt.Errorf("project config file %q contains invalid data:\n%w", filePath, err)
		}

		return nil, fmt.Errorf("failed to load project config from %s:\n%w", filePath, err)
	}

	// Keep track of where this came from.
	cfg.sourcePath = absFilePath
	cfg.dir = filepath.Dir(absFilePath)

	// Lockless component definitions support override merging across files, so
	// validate them only after the complete configuration is assembled.
	// Syntax and unknown fields were already checked by the TOML decoder.
	err = cfg.validateForLockModes(options)
	if err != nil {
		return nil, err
	}

	return cfg, nil
}

func makeAbsolute(referenceDir, filePath string) string {
	if filePath == "" {
		return ""
	}

	if filepath.IsAbs(filePath) {
		return filePath
	}

	return path.Join(referenceDir, filePath)
}

func containsPattern(glob string) bool {
	return strings.ContainsAny(glob, "*?[")
}
