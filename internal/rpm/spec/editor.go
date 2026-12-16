// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package spec

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// EditorMode identifies the implementation that edits an RPM spec.
type EditorMode string

const (
	elseDirective = "%else"

	// EditorLegacy uses the established line-oriented editor.
	// Deprecated: EditorLegacy is deprecated and will be removed in a future
	// release. Use EditorStructural unless legacy behavior is explicitly required.
	EditorLegacy EditorMode = "legacy"
	// EditorStructural uses the lossless structural editor.
	EditorStructural EditorMode = "structural"
)

type editorOptions struct {
	mode                      EditorMode
	preserveReleaseFormatting bool
}

// OpenOption configures [OpenSpec].
type OpenOption func(*editorOptions)

// WithEditor selects the editor implementation used by [OpenSpec].
func WithEditor(mode EditorMode) OpenOption {
	return func(options *editorOptions) {
		options.mode = mode
	}
}

// WithPreservedReleaseFormatting retains existing Release tag casing and spacing
// when updating its value.
func WithPreservedReleaseFormatting() OpenOption {
	return func(options *editorOptions) {
		options.preserveReleaseFormatting = true
	}
}

//nolint:interfacebloat,inamedparam // The facade must cover the established public Spec API.
type specEditor interface {
	Serialize(io.Writer) error
	ReplaceLine(int, string)
	RemoveLine(int)
	RemoveLines(int, int)
	InsertLinesAt([]string, int)
	Visit(Visitor) error
	VisitTags(func(*TagLine, *Context) error) error
	VisitTagsPackage(string, func(*TagLine, *Context) error) error
	SetTag(string, string, string) error
	UpdateExistingTag(string, string, string) error
	UpdateExistingTagFunc(string, string, func(string) (string, error)) error
	RemoveTag(string, string, string) error
	RemoveTagsMatching(string, func(string, string) bool) (int, error)
	AddTag(string, string, string) error
	InsertTag(string, string, string) error
	PrependLines([]string)
	AppendLines([]string)
	PrependLinesToSection(string, string, []string) error
	AppendLinesToSection(string, string, []string) error
	SearchAndReplace(string, string, string, string) error
	AddChangelogEntry(string, string, string, string, time.Time, []string) error
	HasSection(string) (bool, error)
	RemovePatchEntry(string) error
	GetHighestPatchTagNumber() (int, error)
	RemoveSection(string, string) error
	RemoveSubpackage(string) error
	GetTag(string, string) (string, error)
	GetLastTag(string, string) (string, error)
	GetTags(string, string) ([]string, error)
}

// Spec is the public facade for a configuration-selected RPM spec editor.
type Spec struct {
	editor specEditor
}

func updatedTagLine(original, tag, value string, preserveReleaseFormatting bool) string {
	if preserveReleaseFormatting && strings.EqualFold(tag, "Release") {
		prefix, rest, found := strings.Cut(original, ":")
		if found {
			spacing := rest[:len(rest)-len(strings.TrimLeft(rest, " \t"))]

			return prefix + ":" + spacing + value
		}
	}

	return fmt.Sprintf("%s: %s", tag, value)
}

func (s *Spec) activeEditor() specEditor {
	if s.editor == nil {
		s.editor = &legacySpec{}
	}

	return s.editor
}

// OpenSpec reads a spec and selects its editor once. With no option, it uses
// the structural editor.
func OpenSpec(reader io.Reader, options ...OpenOption) (*Spec, error) {
	config := editorOptions{mode: EditorStructural}
	for _, option := range options {
		option(&config)
	}

	var (
		editor specEditor
		err    error
	)

	switch config.mode {
	case EditorLegacy, "":
		editor, err = openLegacySpec(reader, config.preserveReleaseFormatting)
	case EditorStructural:
		editor, err = openStructuralSpec(reader, config.preserveReleaseFormatting)
	default:
		return nil, fmt.Errorf("unknown spec editor %#q", config.mode)
	}

	if err != nil {
		return nil, err
	}

	return &Spec{editor: editor}, nil
}

// Serialize writes the spec contents to writer.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) Serialize(writer io.Writer) error {
	return s.activeEditor().Serialize(writer)
}

// ReplaceLine replaces the line at the specified 0-indexed line number.
func (s *Spec) ReplaceLine(lineNumber int, replacement string) {
	s.activeEditor().ReplaceLine(lineNumber, replacement)
}

// RemoveLine removes the line at the specified 0-indexed line number.
func (s *Spec) RemoveLine(lineNumber int) { s.activeEditor().RemoveLine(lineNumber) }

// RemoveLines removes the lines in the specified 0-indexed range.
func (s *Spec) RemoveLines(start, end int) { s.activeEditor().RemoveLines(start, end) }

// InsertLinesAt inserts lines before the specified 0-indexed line number.
func (s *Spec) InsertLinesAt(lines []string, lineNumber int) {
	s.activeEditor().InsertLinesAt(lines, lineNumber)
}

//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) Visit(visitor Visitor) error {
	return s.activeEditor().Visit(visitor)
}

// VisitTags iterates over all tag lines across all packages, calling the visitor function
// for each one. The visitor receives the parsed [TagLine] and the mutation [Context].
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) VisitTags(visitor func(tagLine *TagLine, ctx *Context) error) error {
	return s.activeEditor().VisitTags(visitor)
}

// VisitTagsPackage iterates over all tag lines in the given package, calling the visitor
// function for each one. The visitor receives the parsed [TagLine] and the mutation [Context].
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) VisitTagsPackage(packageName string, visitor func(tagLine *TagLine, ctx *Context) error) error {
	return s.activeEditor().VisitTagsPackage(packageName, visitor)
}

// SetTag sets the value of a tag in the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) SetTag(pkg, tag, value string) error {
	return s.activeEditor().SetTag(pkg, tag, value)
}

// UpdateExistingTag updates every matching tag in the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) UpdateExistingTag(pkg, tag, value string) error {
	return s.activeEditor().UpdateExistingTag(pkg, tag, value)
}

// UpdateExistingTagFunc updates every matching tag in the specified package to the
// value returned by update for that tag's current value. It stops at the first
// error returned by update. Returns [ErrNoSuchTag] if no matching tag exists.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) UpdateExistingTagFunc(pkg, tag string, update func(current string) (string, error)) error {
	return s.activeEditor().UpdateExistingTagFunc(pkg, tag, update)
}

// RemoveTag removes matching tags from the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) RemoveTag(pkg, tag, value string) error {
	return s.activeEditor().RemoveTag(pkg, tag, value)
}

// RemoveTagsMatching removes tags matched by matcher from the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) RemoveTagsMatching(pkg string, matcher func(string, string) bool) (int, error) {
	return s.activeEditor().RemoveTagsMatching(pkg, matcher)
}

// AddTag adds a tag to the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) AddTag(pkg, tag, value string) error {
	return s.activeEditor().AddTag(pkg, tag, value)
}

// InsertTag inserts a tag in the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) InsertTag(pkg, tag, value string) error {
	return s.activeEditor().InsertTag(pkg, tag, value)
}

// PrependLines adds lines at the start of the spec.
func (s *Spec) PrependLines(lines []string) { s.activeEditor().PrependLines(lines) }

// AppendLines adds lines at the end of the spec.
func (s *Spec) AppendLines(lines []string) { s.activeEditor().AppendLines(lines) }

// PrependLinesToSection adds lines at the start of a section.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) PrependLinesToSection(section, pkg string, lines []string) error {
	return s.activeEditor().PrependLinesToSection(section, pkg, lines)
}

// AppendLinesToSection adds lines at the end of a section.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) AppendLinesToSection(section, pkg string, lines []string) error {
	return s.activeEditor().AppendLinesToSection(section, pkg, lines)
}

// SearchAndReplace replaces matching content in a section.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) SearchAndReplace(section, pkg, regex, replacement string) error {
	return s.activeEditor().SearchAndReplace(section, pkg, regex, replacement)
}

// AddChangelogEntry adds an entry to the changelog section.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) AddChangelogEntry(user, email, version, release string, at time.Time, details []string) error {
	return s.activeEditor().AddChangelogEntry(user, email, version, release, at, details)
}

// HasSection reports whether a section exists.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) HasSection(section string) (bool, error) {
	return s.activeEditor().HasSection(section)
}

// AddPatchEntry registers a patch in the spec. The structural editor returns its assigned
// PatchN number. It returns -1 for the legacy editor, '%patchlist', or registration failures.
func (s *Spec) AddPatchEntry(pkg, filename string) (int, error) {
	switch editor := s.activeEditor().(type) {
	case *structuralSpec:
		return editor.AddPatchEntry(pkg, filename)
	case *legacySpec:
		return -1, editor.AddPatchEntry(pkg, filename)
	default:
		return -1, fmt.Errorf("unsupported spec editor %T", editor)
	}
}

// RemovePatchEntry removes patch references matching pattern.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) RemovePatchEntry(pattern string) error {
	return s.activeEditor().RemovePatchEntry(pattern)
}

// GetHighestPatchTagNumber returns the highest PatchN tag number.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) GetHighestPatchTagNumber() (int, error) {
	return s.activeEditor().GetHighestPatchTagNumber()
}

// RemoveSection removes a section from the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) RemoveSection(section, pkg string) error {
	return s.activeEditor().RemoveSection(section, pkg)
}

// RemoveSubpackage removes all sections for a sub-package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) RemoveSubpackage(pkg string) error {
	return s.activeEditor().RemoveSubpackage(pkg)
}

// GetTag returns the first matching tag in the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) GetTag(pkg, tag string) (string, error) {
	return s.activeEditor().GetTag(pkg, tag)
}

// GetTags returns the values of every matching tag in the specified package, in
// spec order. Returns [ErrNoSuchTag] if no matching tag exists.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) GetTags(pkg, tag string) ([]string, error) {
	return s.activeEditor().GetTags(pkg, tag)
}

// GetLastTag returns the final matching tag in the specified package.
//
//nolint:wrapcheck // Preserve errors returned by the selected editor.
func (s *Spec) GetLastTag(pkg, tag string) (string, error) {
	return s.activeEditor().GetLastTag(pkg, tag)
}
