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
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)

			version := "1"
			if testCase.newVersion {
				version = "2"
			}

			content := withDevelSubpackage(
				renderTestSpec(version, "%autorelease -b "+testCase.current+testCase.options+" -e test", "%autochangelog\n"),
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
				assert.Contains(t, string(result), "Release: %autorelease"+testCase.want+testCase.options+" -e test\n")
				assert.Contains(t, string(result), "Release: %autorelease"+testCase.want+" -n\n")
			}
		})
	}
}
