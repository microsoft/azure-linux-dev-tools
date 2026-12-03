// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package projectconfig

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"dario.cat/mergo"
	"github.com/brunoga/deep"
)

// Encapsulates loaded project configuration.
type ProjectConfig struct {
	// Basic project info.
	Project ProjectInfo `toml:"project,omitempty" json:"project,omitempty" jsonschema:"title=Project Info,description=Basic project information"`
	// Definitions of component groups.
	ComponentGroups map[string]ComponentGroupConfig `toml:"component-groups,omitempty" json:"componentGroups,omitempty" jsonschema:"title=Component Groups,description=Mapping of component group names to configurations"`
	// Definitions of components.
	Components map[string]ComponentConfig `toml:"components,omitempty" json:"components,omitempty" jsonschema:"title=Components,description=Mapping of component names to configurations"`
	// Definitions of images.
	Images map[string]ImageConfig `toml:"images,omitempty" json:"images,omitempty" jsonschema:"title=Images,description=Mapping of image names to configurations"`
	// Definitions of distros.
	Distros map[string]DistroDefinition `toml:"distros,omitempty" json:"distros,omitempty" jsonschema:"title=Distros,description=Mapping of distro names to their definitions"`
	// Reusable resource definitions (e.g., RPM repositories) referenced from
	// elsewhere in the configuration.
	Resources ResourcesConfig `toml:"resources,omitempty" json:"resources,omitempty" jsonschema:"title=Resources,description=Reusable named resource definitions"`
	// Configuration for tools used by azldev.
	Tools ToolsConfig `toml:"tools,omitempty" json:"tools,omitempty" jsonschema:"title=Tools configuration,description=Configuration for tools used by azldev"`

	// DefaultComponentConfig is the project-wide default applied to every component before any
	// component-group or component-level config is considered. It is the lowest-priority layer in
	// the component publish config resolution order.
	DefaultComponentConfig ComponentConfig `toml:"default-component-config,omitempty" json:"defaultComponentConfig,omitempty" jsonschema:"title=Default component config,description=Project-wide default applied to all components before group and component overrides"`

	// DefaultPackageConfig is the project-wide default applied to every binary package before any
	// package-group or component-level config is considered. It is the lowest-priority layer in the
	// package config resolution order.
	DefaultPackageConfig PackageConfig `toml:"default-package-config,omitempty" json:"defaultPackageConfig,omitempty" jsonschema:"title=Default package config,description=Project-wide default applied to all binary packages before group and component overrides"`

	// Definitions of package groups with shared configuration.
	PackageGroups map[string]PackageGroupConfig `toml:"package-groups,omitempty" json:"packageGroups,omitempty" jsonschema:"title=Package groups,description=Mapping of package group names to configurations for publish-time routing"`

	// Definitions of individual tests.
	Tests map[string]TestDefinition `toml:"tests,omitempty" json:"tests,omitempty" jsonschema:"title=Tests,description=Mapping of test names to configurations"`

	// Project-wide TMT discovery metadata.
	Tmt *TmtDiscoveryConfig `toml:"tmt,omitempty" json:"tmt,omitempty" jsonschema:"title=TMT discovery,description=Project-wide TMT discovery metadata"`

	// Definitions of named test groups.
	TestGroups map[string]TestGroup `toml:"test-groups,omitempty" json:"testGroups,omitempty" jsonschema:"title=Test Groups,description=Mapping of test group names to configurations"`

	// Definitions of named Azure VM size groups for external test orchestration.
	SKUGroups map[string]SKUGroup `toml:"sku-groups,omitempty" json:"skuGroups,omitempty" jsonschema:"title=SKU Groups,description=Mapping of SKU group names to Azure VM size lists"`

	// Metadata keyed by Azure VM size for external test parameter resolution.
	VMSKUs map[string]map[string]any `toml:"vm-skus,omitempty" json:"vmSkus,omitempty" jsonschema:"title=VM SKUs,description=Per-VM-size metadata used for test parameter resolution"`

	// Root config file path; not serialized.
	RootConfigFilePath string `toml:"-" json:"-"`
	// Map from component names to groups they belong to; not serialized.
	GroupsByComponent map[string][]string `toml:"-" json:"-"`
	// LocklessComponents is the project-root component selection; not serialized.
	LocklessComponents map[string]bool `toml:"-" json:"-"`
}

// Constructs a default (empty) project configuration.
func NewProjectConfig() ProjectConfig {
	return ProjectConfig{
		Project:           ProjectInfo{},
		ComponentGroups:   make(map[string]ComponentGroupConfig),
		Components:        make(map[string]ComponentConfig),
		Images:            make(map[string]ImageConfig),
		Distros:           make(map[string]DistroDefinition),
		Resources:         ResourcesConfig{RpmRepos: make(map[string]RpmRepoResource)},
		GroupsByComponent: make(map[string][]string),
		PackageGroups:     make(map[string]PackageGroupConfig),
		Tests:             make(map[string]TestDefinition),
		TestGroups:        make(map[string]TestGroup),
		SKUGroups:         make(map[string]SKUGroup),
		VMSKUs:            make(map[string]map[string]any),
	}
}

// Validates the configuration, returning an error if any semantic errors are found.
func (cfg *ProjectConfig) Validate() error {
	return cfg.validate(false)
}

// validate checks the assembled project configuration. Lockless component
// definitions are validated here because a single file may be partial.
func (cfg *ProjectConfig) validate(withoutLockfile bool) error {
	return cfg.validateWithSpecComponents(withoutLockfile, nil)
}

func (cfg *ProjectConfig) validateWithSpecComponents(
	withoutLockfile bool,
	specComponentNames map[string]struct{},
) error {
	err := projectConfigValidator.Struct(cfg)
	if err != nil {
		return fmt.Errorf("config error:\n%w", err)
	}

	if err := cfg.validateLocklessComponents(withoutLockfile); err != nil {
		return err
	}

	if err := validateComponentGroupMembership(cfg.ComponentGroups, cfg.Components); err != nil {
		return err
	}

	if err := validatePackageGroupMembership(cfg.PackageGroups); err != nil {
		return err
	}

	if err := validateImages(cfg); err != nil {
		return err
	}

	if err := validateNewTestReferences(cfg.Tests, cfg.TestGroups, cfg.Components, cfg.Images); err != nil {
		return err
	}

	if err := cfg.validateComponentTMT(); err != nil {
		return err
	}

	if err := validateTmtDistGit(cfg.Tmt, cfg.Components, specComponentNames); err != nil {
		return err
	}

	if err := validateRpmRepos(cfg.Resources.RpmRepos); err != nil {
		return err
	}

	if err := validateRpmRepoSetTemplates(cfg.Resources.RpmRepoSetTemplates); err != nil {
		return err
	}

	if err := validateRpmRepoSets(cfg.Resources.RpmRepoSets); err != nil {
		return err
	}

	// Expand sets into the effective flat map and surface any structural / collision
	// errors. We rebuild the effective map once here for use by the input validator.
	effectiveRepos, err := cfg.Resources.EffectiveRpmRepos()
	if err != nil {
		return err
	}

	return validateDistroVersionInputs(cfg.Distros, &cfg.Resources, effectiveRepos)
}

func (cfg *ProjectConfig) validateComponentTMT() error {
	for name, component := range cfg.Components {
		if component.Tests != nil {
			component.Name = name
			if _, err := cfg.ResolveComponentTests(&component); err != nil {
				return err
			}
		}
	}

	validateDefaults := func(scope string, tests *ComponentTestsConfig) error {
		if tests == nil || tests.Tmt == nil {
			return nil
		}

		_, err := tests.Tmt.testDefinition(scope + "default-component-config.tests.tmt")

		return err
	}
	if err := validateDefaults("", cfg.DefaultComponentConfig.Tests); err != nil {
		return err
	}

	for name, group := range cfg.ComponentGroups {
		if err := validateDefaults("component-groups."+name+".", group.DefaultComponentConfig.Tests); err != nil {
			return err
		}
	}

	for name, distro := range cfg.Distros {
		for versionName, version := range distro.Versions {
			scope := "distros." + name + ".versions." + versionName + "."
			if err := validateDefaults(scope, version.DefaultComponentConfig.Tests); err != nil {
				return err
			}
		}
	}

	return nil
}

func (cfg *ProjectConfig) validateLocklessComponents(withoutLockfile bool) error {
	lockless := make(map[string]ComponentConfig)

	for name, component := range cfg.Components {
		if withoutLockfile || cfg.LocklessComponents[name] {
			lockless[name] = component
		}
	}

	if err := validateComponentStructs(lockless); err != nil {
		return err
	}

	return validateComponentConfigs(lockless, true)
}

// validateImages runs the image-scoped validations: capabilities, architectures,
// and SKU groups.
func validateImages(cfg *ProjectConfig) error {
	if err := validateImageCapabilities(cfg.Images); err != nil {
		return err
	}

	if err := validateImageArchitectures(cfg.Images); err != nil {
		return err
	}

	if err := validateSKUGroups(cfg.SKUGroups, cfg.Images); err != nil {
		return err
	}

	return nil
}

func validateSKUGroups(
	groups map[string]SKUGroup,
	images map[string]ImageConfig,
) error {
	for groupName, group := range groups {
		if err := validateSKUGroupDefinition(groupName, group); err != nil {
			return err
		}
	}

	for imageName, image := range images {
		if image.Tests == nil {
			continue
		}

		for _, ref := range image.Tests.Tests {
			for _, skuGroup := range ref.SKUGroups {
				if strings.TrimSpace(skuGroup) == "" {
					return fmt.Errorf("%w: image %#q lists an empty or whitespace-only sku-group %#q",
						ErrInvalidSKUGroup, imageName, skuGroup)
				}

				group, defined := groups[skuGroup]
				if !defined {
					return fmt.Errorf("%w %#q for image %#q", ErrUndefinedSKUGroup, skuGroup, imageName)
				}

				if err := checkSKUGroupArchMatchesImage(imageName, image, skuGroup, group); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// validateSKUGroupDefinition checks a single SKU group's arch and VM sizes.
func validateSKUGroupDefinition(groupName string, group SKUGroup) error {
	switch group.Arch {
	case SKUArchAMD64, SKUArchARM64:
	case "":
		return fmt.Errorf("%w %#q: 'arch' is required (one of %#q, %#q)",
			ErrInvalidSKUGroup, groupName, SKUArchAMD64, SKUArchARM64)
	default:
		return fmt.Errorf("%w %#q: invalid arch %#q (must be %#q or %#q)",
			ErrInvalidSKUGroup, groupName, group.Arch, SKUArchAMD64, SKUArchARM64)
	}

	if len(group.VMSizes) == 0 {
		return fmt.Errorf("%w %#q: vm-sizes must contain at least one value", ErrInvalidSKUGroup, groupName)
	}

	seen := make(map[string]struct{}, len(group.VMSizes))
	for _, vmSize := range group.VMSizes {
		if trimmed := strings.TrimSpace(vmSize); vmSize != trimmed || trimmed == "" {
			return fmt.Errorf("%w %#q: vm-sizes must contain non-empty values without surrounding whitespace",
				ErrInvalidSKUGroup, groupName)
		}

		if _, ok := seen[vmSize]; ok {
			return fmt.Errorf("%w %#q: duplicate VM size %#q", ErrInvalidSKUGroup, groupName, vmSize)
		}

		seen[vmSize] = struct{}{}
	}

	return nil
}

// checkSKUGroupArchMatchesImage ensures a SKU group referenced by an
// arch-restricted image targets an architecture the image supports, mapping the
// group's SKU arch token (amd64/arm64) to the image arch name (x86_64/aarch64).
// Images with no declared architectures are unrestricted and skip the check.
func checkSKUGroupArchMatchesImage(imageName string, image ImageConfig, groupName string, group SKUGroup) error {
	if len(image.Architectures) == 0 {
		return nil
	}

	imageArch, found := ImageArchitectureForSKUArch(group.Arch)
	if !found {
		// An unrecognized group.Arch is already rejected by the arch enum check above.
		return nil
	}

	if !image.SupportsArchitecture(imageArch) {
		return fmt.Errorf(
			"%w: group %#q (%s/%s) referenced by image %#q which supports %v",
			ErrSKUGroupArchMismatch, groupName, group.Arch, imageArch, imageName, image.Architectures,
		)
	}

	return nil
}

// validateRpmRepos checks each RPM repo definition for structural validity,
// including the map key.
func validateRpmRepos(repos map[string]RpmRepoResource) error {
	for name, repo := range repos {
		if err := validateRpmRepoName(name); err != nil {
			return fmt.Errorf("rpm-repo:\n%w", err)
		}

		if err := validateRpmRepo(name, &repo); err != nil {
			return err
		}
	}

	return nil
}

// validateRpmRepoSetTemplates checks each repo-set template definition for
// structural validity, including the map key.
func validateRpmRepoSetTemplates(templates map[string]RpmRepoSetTemplate) error {
	for name, tmpl := range templates {
		if err := validateRpmRepoName(name); err != nil {
			return fmt.Errorf("rpm-repo-set-template:\n%w", err)
		}

		if err := validateRpmRepoSetTemplate(name, &tmpl); err != nil {
			return err
		}
	}

	return nil
}

// validateRpmRepoSets checks the structural validity of each set's map key. The
// per-set body (template reference, base-uri, etc.) is validated lazily during
// expansion in [ResourcesConfig.EffectiveRpmRepos].
func validateRpmRepoSets(sets map[string]RpmRepoSet) error {
	for name := range sets {
		if err := validateRpmRepoName(name); err != nil {
			return fmt.Errorf("rpm-repo-set:\n%w", err)
		}
	}

	return nil
}

// validateDistroVersionInputs verifies that every repo or repo-set name referenced
// from a distro version's [DistroVersionDefinition.Inputs] resolves, that no
// effective repo is produced more than once, and that the effective rpm-build
// list does not include repos with a local `gpg-key` (which mock cannot resolve
// inside the chroot).
func validateDistroVersionInputs(
	distros map[string]DistroDefinition,
	resources *ResourcesConfig,
	effectiveRepos map[string]RpmRepoResource,
) error {
	for distroName, distro := range distros {
		for versionName, version := range distro.Versions {
			rpmBuild, err := version.EffectiveRpmBuildRepos(resources)
			if err != nil {
				return fmt.Errorf("distro %q version %q:\n%w", distroName, versionName, err)
			}

			for _, name := range rpmBuild {
				repo, ok := effectiveRepos[name]
				if !ok {
					return fmt.Errorf(
						"distro %q version %q inputs.rpm-build references undefined rpm-repo %q",
						distroName, versionName, name,
					)
				}

				if repo.IsLocalGPGKey() {
					return fmt.Errorf(
						"distro %q version %q inputs.rpm-build references rpm-repo %q which has a local "+
							"`gpg-key` (%q); local keys are not yet supported for mock builds (mock would "+
							"evaluate the path inside the chroot) — use an http(s) URI, or only reference "+
							"this repo from inputs.image-build",
						distroName, versionName, name, repo.GPGKey,
					)
				}
			}

			imageBuild, err := version.EffectiveImageBuildRepos(resources)
			if err != nil {
				return fmt.Errorf("distro %q version %q:\n%w", distroName, versionName, err)
			}

			for _, name := range imageBuild {
				if _, ok := effectiveRepos[name]; !ok {
					return fmt.Errorf(
						"distro %q version %q inputs.image-build references undefined rpm-repo %q",
						distroName, versionName, name,
					)
				}
			}
		}
	}

	return nil
}

// validateComponentGroupMembership checks that every component name listed in a component
// group's explicit [ComponentGroupConfig.Components] member refers to a component defined
// in the project's top-level components map. All offending references are reported together.
func validateComponentGroupMembership(
	groups map[string]ComponentGroupConfig, components map[string]ComponentConfig,
) error {
	// Iterate in sorted order for deterministic error reporting.
	groupNames := make([]string, 0, len(groups))
	for name := range groups {
		groupNames = append(groupNames, name)
	}

	sort.Strings(groupNames)

	var errs []error

	for _, groupName := range groupNames {
		group := groups[groupName]
		for _, member := range group.Components {
			if _, ok := components[member]; !ok {
				errs = append(errs, fmt.Errorf(
					"%w: component group %#q references component %#q, which is not defined in [components]",
					ErrUndefinedComponent, groupName, member,
				))
			}
		}
	}

	return errors.Join(errs...)
}

// validatePackageGroupMembership checks that no binary package name appears in more than one
// package group. A package may belong to at most one group to keep routing unambiguous, but it
// may also be left ungrouped.
func validatePackageGroupMembership(groups map[string]PackageGroupConfig) error {
	// Track which group each package name was first seen in.
	seenIn := make(map[string]string, len(groups))

	for groupName, group := range groups {
		for _, pkg := range group.Packages {
			if firstGroup, already := seenIn[pkg]; already && firstGroup != groupName {
				return fmt.Errorf(
					"package %#q appears in both package-group %#q and %#q; a package may only belong to one group",
					pkg, firstGroup, groupName,
				)
			}

			seenIn[pkg] = groupName
		}
	}

	return nil
}

// validateImageCapabilities enforces mutual exclusivity among delivery-kind
// capability flags. At most one of machine-bootable, container, wsl, and
// installer-media may be true for a single image.
func validateImageCapabilities(images map[string]ImageConfig) error {
	for imageName, image := range images {
		var trueKinds []string

		if image.Capabilities.IsMachineBootable() {
			trueKinds = append(trueKinds, "machine-bootable")
		}

		if image.Capabilities.IsContainer() {
			trueKinds = append(trueKinds, "container")
		}

		if image.Capabilities.IsWSL() {
			trueKinds = append(trueKinds, "wsl")
		}

		if image.Capabilities.IsInstallerMedia() {
			trueKinds = append(trueKinds, "installer-media")
		}

		if len(trueKinds) > 1 {
			return fmt.Errorf(
				"%w: image %#q sets mutually exclusive capabilities to true (%s); "+
					"at most one of machine-bootable, container, wsl, installer-media may be true",
				ErrContradictingImageCapabilities,
				imageName,
				strings.Join(trueKinds, ", "),
			)
		}
	}

	return nil
}

func validateImageArchitectures(images map[string]ImageConfig) error {
	for imageName, image := range images {
		// Architectures is optional: an unset list means the image is
		// unrestricted, so images.toml files predating this field remain valid.
		if len(image.Architectures) == 0 {
			continue
		}

		if err := validateArchitectureList(
			fmt.Sprintf("images.%s.architectures", imageName),
			image.Architectures,
		); err != nil {
			return err
		}
	}

	return nil
}

func validateArchitectureList(field string, architectures []string) error {
	seen := make(map[string]struct{}, len(architectures))
	supported := SupportedImageArchitectures()

	for _, arch := range architectures {
		if !slices.Contains(supported, arch) {
			return fmt.Errorf(
				"%s contains unsupported architecture %#q; supported architectures: %s",
				field,
				arch,
				strings.Join(supported, ", "),
			)
		}

		if _, duplicate := seen[arch]; duplicate {
			return fmt.Errorf("%s contains duplicate architecture %#q", field, arch)
		}

		seen[arch] = struct{}{}
	}

	return nil
}

// Default project-relative paths used when the corresponding [ProjectInfo]
// field is unset. Applied by [ProjectInfo.ApplyProjectDefaults].
const (
	DefaultLogDir           = "build/logs"
	DefaultWorkDir          = "build/work"
	DefaultOutputDir        = "out"
	DefaultLockDir          = "locks"
	DefaultRenderedSpecsDir = "specs"
)

// Basic information regarding a project.
type ProjectInfo struct {
	// Human-readable description of this project.
	Description string `toml:"description,omitempty" json:"description,omitempty" jsonschema:"title=Description,description=Human readable project description"`

	// Path to log directory to use for this project.
	LogDir string `toml:"log-dir,omitempty" json:"logDir,omitempty" jsonschema:"title=Log Directory,description=Path to the log directory,example=logs"`
	// Path to temp work directory to use for this project.
	WorkDir string `toml:"work-dir,omitempty" json:"workDir,omitempty" jsonschema:"title=Work Directory,description=Path to temporary working directory,example=work"`
	// Path to output directory to use for this project.
	OutputDir string `toml:"output-dir,omitempty" json:"outputDir,omitempty" jsonschema:"title=Output Directory,description=Path to the output directory,example=out"`

	// Path to the output directory for rendered specs (component render).
	RenderedSpecsDir string `toml:"rendered-specs-dir,omitempty" json:"renderedSpecsDir,omitempty" jsonschema:"title=Rendered Specs Directory,description=Output directory for rendered specs,example=SPECS"`

	// Path to the directory for per-component lock files.
	LockDir string `toml:"lock-dir,omitempty" json:"lockDir,omitempty" jsonschema:"title=Lock Directory,description=Directory for per-component lock files,default=locks"`

	// Default-selected distro. May be overridden at runtime.
	DefaultDistro DistroReference `toml:"default-distro,omitempty" json:"defaultDistro,omitempty" jsonschema:"title=Default Distro,description=Default selected distro reference"`

	// Default email address used for synthetic changelog entries and commits
	// when no author email is available (e.g. when no synthetic commits exist).
	DefaultAuthorEmail string `toml:"default-author-email,omitempty" json:"defaultAuthorEmail,omitempty" jsonschema:"title=Default Author Email,description=Default email for synthetic changelog entries and commits"`
}

// Mutates the project info, updating it with overrides present in other.
func (p *ProjectInfo) MergeUpdatesFrom(other *ProjectInfo) error {
	err := mergo.Merge(p, other, mergo.WithOverride)
	if err != nil {
		return fmt.Errorf("failed to merge project info:\n%w", err)
	}

	return nil
}

// Returns a copy of the project info with relative file paths converted to absolute
// file paths (relative to referenceDir, not the current working directory).
func (p *ProjectInfo) WithAbsolutePaths(referenceDir string) *ProjectInfo {
	// First deep-copy ourselves.
	//
	// NOTE: We use the panicking MustCopy() because copying should only fail if the input *type*
	// is invalid. Since we're always using the same type, we never expect to see a runtime error
	// here.
	result := deep.MustCopy(p)

	result.LogDir = makeAbsolute(referenceDir, result.LogDir)
	result.WorkDir = makeAbsolute(referenceDir, result.WorkDir)
	result.OutputDir = makeAbsolute(referenceDir, result.OutputDir)
	result.RenderedSpecsDir = makeAbsolute(referenceDir, result.RenderedSpecsDir)
	result.LockDir = makeAbsolute(referenceDir, result.LockDir)

	return result
}

// ApplyProjectDefaults fills in any unset path fields with their project-relative
// defaults. Should be called once after all config files have been merged, so that
// user-provided values always win over defaults.
//
// To add a new path default:
//  1. Define a `Default<Field>` constant above
//  2. Add a line below
func (p *ProjectInfo) ApplyProjectDefaults(projectDir string) {
	setIfEmpty(&p.LogDir, projectDir, DefaultLogDir)
	setIfEmpty(&p.WorkDir, projectDir, DefaultWorkDir)
	setIfEmpty(&p.OutputDir, projectDir, DefaultOutputDir)
	setIfEmpty(&p.LockDir, projectDir, DefaultLockDir)
	setIfEmpty(&p.RenderedSpecsDir, projectDir, DefaultRenderedSpecsDir)
}

func setIfEmpty(field *string, projectDir, relPath string) {
	if *field == "" {
		*field = makeAbsolute(projectDir, relPath)
	}
}
