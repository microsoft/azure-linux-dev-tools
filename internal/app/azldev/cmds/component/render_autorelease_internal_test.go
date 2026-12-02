// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeProcessedAutoreleaseBase(t *testing.T) {
	for _, testCase := range []struct {
		name, current, unbased, want string
		options                      string
		modern, newVersion           bool
		conditional                  bool
	}{
		{name: "offset preceding history", current: "9", unbased: "3", want: " -b 8"},
		{name: "one release short", current: "9", unbased: "9", want: " -b 2"},
		{name: "history already reaches next release", current: "9", unbased: "10"},
		{name: "history already exceeds current", current: "9", unbased: "12"},
		{name: "first release still advances", current: "1", unbased: "1", want: " -b 2"},
		{
			name: "prerelease counter excludes prefix", current: "9", unbased: "Calculated release number: 3\n",
			options: " -p", want: " -b 8",
		},
		{name: "modern base unchanged", current: "9", modern: true, want: " -b 9"},
		{name: "new version keeps upstream base", current: "42", newVersion: true, want: " -b 42"},
		{name: "conditional migration base", current: "9", unbased: "3", want: " -b 8", conditional: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)

			version := "1"
			if testCase.newVersion {
				version = "2"
			}

			release := "%autorelease -b " + testCase.current + testCase.options + " -e test"
			if testCase.conditional {
				release = "%{?autorelease:%{autorelease -b " + testCase.current + " -e test}}%{!?autorelease:1%{?dist}}"
			}

			content := withDevelSubpackage(
				renderTestSpec(version, release, "%autochangelog\n"),
				"%autorelease -b 100 -n")

			const path = testRenderStagingDir + "/curl.spec"
			require.NoError(t, fileutils.WriteFile(env.FS(), path, []byte(content), fileperms.PublicFile))

			previous := "## RPMAUTOSPEC: autorelease, autochangelog\n" + renderTestSpec("1", "9", "")
			if testCase.modern {
				previous = renderTestSpec("1", "%autorelease -b 9", "%autochangelog\n")
			}

			update := &locklessRenderUpdate{
				repoRoot: "/project", path: "SPECS/c/curl", history: lastRender{spec: previous},
			}

			history := &fakeRenderNEVRHistory{}
			if testCase.unbased != "" {
				history.unbased = testCase.unbased
			}

			opened := stubRenderNEVRHistory(t, history)

			require.NoError(t, normalizeProcessedAutoreleaseBase(env.Env, path, update))
			result, err := fileutils.ReadFile(env.FS(), path)
			require.NoError(t, err)

			if testCase.modern || testCase.newVersion {
				assert.Zero(t, *opened)
				assert.Equal(t, content, string(result))
			} else {
				assert.Equal(t, 1, *opened)
				assert.True(t, history.removed)

				want := "%autorelease" + testCase.want + testCase.options + " -e test"
				if testCase.conditional {
					want = "%{?autorelease:%{autorelease" + testCase.want + " -e test}}%{!?autorelease:1%{?dist}}"
				}

				assert.Contains(t, string(result), "Release: "+want+"\n")
				assert.Contains(t, string(result), "Release: %autorelease"+testCase.want+" -n\n")
			}
		})
	}
}

func TestRenderAutoreleaseOption(t *testing.T) {
	for _, testCase := range []struct {
		release, base string
		found         bool
		prerelease    bool
	}{
		{release: "%{?autorelease}%{!?autorelease:1 -b 99 -p}"},
		{release: "%{?autorelease:%{autorelease -b 9 -p}}%{!?autorelease:1 -b 99}", base: "9", found: true, prerelease: true},
		{release: "%{autorelease -e %{?suffix:some -b 99 -p} -b7}", base: "7", found: true},
		{release: `%autorelease -e "test -b 99 -p" -b=8`, base: "8", found: true},
		{release: "%{autorelease -b invalid}", base: "invalid", found: true},
		{release: "%{autorelease -b}", found: true},
		{release: "%%{autorelease -b 99 -p}"},
	} {
		t.Run(testCase.release, func(t *testing.T) {
			base, found, err := renderAutoreleaseOption(testCase.release, "-b")
			require.NoError(t, err)
			assert.Equal(t, testCase.base, base)
			assert.Equal(t, testCase.found, found)

			_, prerelease, err := renderAutoreleaseOption(testCase.release, "-p")
			require.NoError(t, err)
			assert.Equal(t, testCase.prerelease, prerelease)
		})
	}
}

func TestStripAutoreleaseBase(t *testing.T) {
	const (
		release = "%{?autorelease:%{autorelease -p -b 9 -e %{?suffix:some -b 99}}}%{!?autorelease:1 -b 77}"
		want    = "%{?autorelease:%{autorelease -p -e %{?suffix:some -b 99}}}%{!?autorelease:1 -b 77}"
	)

	got, err := stripAutoreleaseBase(release)
	require.NoError(t, err)
	assert.Equal(t, want, got)
}
