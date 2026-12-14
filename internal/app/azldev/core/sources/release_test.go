// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sources_test

import (
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/spec"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReleaseUsesAutorelease(t *testing.T) {
	for _, testCase := range []struct {
		value    string
		expected bool
	}{
		// Basic forms.
		{"%autorelease", true},
		{"%{autorelease}", true},

		// Braced form with arguments (e.g., 389-ds-base).
		{"%{autorelease -n %{?with_asan:-e asan}}%{?dist}", true},
		{"%{autorelease -e asan}", true},

		// Conditional forms (e.g., gnutls, keylime-agent-rust).
		{"%{?autorelease}%{!?autorelease:1%{?dist}}", true},
		{"%{?autorelease}", true},
		{"%{?autorelease:%{autorelease -b 9}}%{!?autorelease:1%{?dist}}", true},
		{"%{?autorelease:%{autorelease}}%{!?autorelease:1%{?dist}}", true},

		// Conditional forms with a fallback value are NOT autorelease — the fallback
		// means we cannot conclusively determine that autorelease is being used.
		{"%{!?autorelease:1%{?dist}}", false},
		{"%{?autorelease:1%{?dist}}", false},

		// False positives (e.g., python-pyodbc).
		{"%{autorelease_suffix}", false},
		{"%{?autorelease_extra}", false},

		// Static release values.
		{"1", false},
		{"1%{?dist}", false},
		{"3%{?dist}.1", false},
		{"", false},
	} {
		t.Run(testCase.value, func(t *testing.T) {
			assert.Equal(t, testCase.expected, sources.ReleaseUsesAutorelease(testCase.value))
		})
	}
}

func TestBumpStaticRelease(t *testing.T) {
	for _, testCase := range []struct {
		name, value string
		commits     int
		expected    string
		wantErr     bool
	}{
		// Accepted forms: bare integer or integer + dist macro.
		{"simple integer", "1", 3, "4", false},
		{"with conditional dist tag", "1%{?dist}", 2, "3%{?dist}", false},
		{"non-conditional dist tag", "1%{dist}", 2, "3%{dist}", false},
		{"larger base", "10%{?dist}", 5, "15%{?dist}", false},
		{"single commit", "1%{?dist}", 1, "2%{?dist}", false},

		// Rejected: no leading integer.
		{"no leading int", "%{?dist}", 1, "", true},
		{"empty string", "", 1, "", true},

		// Rejected: unknown macros in suffix.
		{"other macros", "17%{someothermacro}%{?dist}", 3, "", true},
		{"macro before dist", "0%{rc_subver}%{?dist}", 1, "", true},

		// Rejected: dotted decimal releases.
		{"dotted with beta suffix", "1.39.b1%{?dist}", 3, "", true},
		{"dotted simple", "1.2%{?dist}", 2, "", true},
		{"dotted no suffix", "1.10", 5, "", true},
		{"dotted zero prefix", "0.1", 1, "", true},

		// Rejected: trailing dot.
		{"trailing dot before dist", "1.%{?dist}", 1, "", true},
		{"trailing dot no suffix", "1.", 1, "", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			result, err := sources.BumpStaticRelease(testCase.value, testCase.commits)
			if testCase.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, testCase.expected, result)
			}
		})
	}
}

func TestGetReleaseTagValue(t *testing.T) {
	makeSpec := func(release string) string {
		return "Name: test-package\nVersion: 1.0.0\nRelease: " + release + "\nSummary: Test\n"
	}

	for _, testCase := range []struct {
		name, specContent, expected string
		wantErr                     bool
		options                     []spec.OpenOption
	}{
		{name: "static with dist", specContent: makeSpec("1%{?dist}"), expected: "1%{?dist}"},
		{name: "autorelease", specContent: makeSpec("%autorelease"), expected: "%autorelease"},
		{name: "braced autorelease", specContent: makeSpec("%{autorelease}"), expected: "%{autorelease}"},
		{
			name:        "last repeated conditional release with legacy editor",
			specContent: "Name: test-package\nVersion: 1.0.0\n%if 0\nRelease: 1\n%else\nRelease: 2\n%endif\n",
			expected:    "2",
		},
		{
			name:        "last repeated conditional release with structural editor",
			specContent: "Name: test-package\nVersion: 1.0.0\n%if 0\nRelease: 1\n%else\nRelease: 2\n%endif\n",
			expected:    "2",
			options:     []spec.OpenOption{spec.WithEditor(spec.EditorStructural)},
		},
		{
			name:        "no release tag with legacy editor",
			specContent: "Name: test-package\nVersion: 1.0.0\nSummary: Test\n",
			wantErr:     true,
		},
		{
			name:        "no release tag with structural editor",
			specContent: "Name: test-package\nVersion: 1.0.0\nSummary: Test\n",
			options:     []spec.OpenOption{spec.WithEditor(spec.EditorStructural)},
			wantErr:     true,
		},
		{
			name:        "empty final release tag with legacy editor",
			specContent: "Name: test-package\nVersion: 1.0.0\nRelease: 1\nRelease:\n",
			wantErr:     true,
		},
		{
			name:        "empty final release tag with structural editor",
			specContent: "Name: test-package\nVersion: 1.0.0\nRelease: 1\nRelease:\n",
			options:     []spec.OpenOption{spec.WithEditor(spec.EditorStructural)},
			wantErr:     true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := testctx.NewCtx()
			specPath := "/test.spec"

			err := fileutils.WriteFile(ctx.FS(), specPath, []byte(testCase.specContent), 0o644)
			require.NoError(t, err)

			result, err := sources.GetReleaseTagValue(ctx.FS(), specPath, testCase.options...)
			if testCase.wantErr {
				require.ErrorIs(t, err, spec.ErrNoSuchTag)
			} else {
				require.NoError(t, err)
				assert.Equal(t, testCase.expected, result)
			}
		})
	}
}

func TestGetReleaseTagValue_FileNotFound(t *testing.T) {
	ctx := testctx.NewCtx()
	_, err := sources.GetReleaseTagValue(ctx.FS(), "/nonexistent.spec")
	require.Error(t, err)
}
