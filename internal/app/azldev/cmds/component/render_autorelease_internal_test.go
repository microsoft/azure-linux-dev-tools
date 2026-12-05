// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"bytes"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/spec"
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
		conditional, indirect        bool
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
		{name: "indirect migration base", current: "9", unbased: "3", want: " -b 8", indirect: true},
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
			if testCase.indirect {
				content = "%global rel " + release + "\n" +
					strings.Replace(content, "Release: "+release+"\n", "Release: %{rel}\n", 1)
			}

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

				if testCase.indirect {
					assert.Contains(t, string(result), "%global rel "+want+"\n")
					assert.Contains(t, string(result), "Release: %{rel}\n")
				} else {
					assert.Contains(t, string(result), "Release: "+want+"\n")
				}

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

func TestPrepareLocklessSpec_IndirectAutoreleaseBase(t *testing.T) {
	for _, editor := range []spec.EditorMode{spec.EditorLegacy, spec.EditorStructural} {
		for _, testCase := range []struct {
			name, version, previous, want, second string
			processed                             bool
		}{
			{name: "initial render", version: "1", want: " -b 10", second: " -b 5"},
			{name: "new version", version: "2", previous: " -b 11", want: " -b 10", second: " -b 5"},
			{name: "carry committed base", version: "1", previous: " -b 11", want: " -b 11", second: " -b 11"},
			{name: "carry omitted base", version: "1", previous: " ", want: ""},
			{
				name: "legacy prerelease base", version: "1", previous: " -b 11",
				want: " -b 9", second: " -b 9", processed: true,
			},
		} {
			t.Run(string(editor)+"/"+testCase.name, func(t *testing.T) {
				env := testutils.NewTestEnv(t)
				env.CmdFactory.RunAndGetOutputHandler = skipUpstreamAmend(nil)

				const definition = "\t%global\trel\t%{autorelease -b 7 -e test -p -n}\n"

				content := definition +
					"%define secondrel %{autorelease -b 2 -e second}\n" +
					"%global unused %{autorelease -b 99}\n" +
					"%global staticrel 6\n" +
					withDevelSubpackage(renderTestSpec(testCase.version, "%{rel}", "%autochangelog\n"), "%{rel}")
				content = strings.Replace(content, "%changelog\n",
					"%package static\nSummary: Static subpackage\nRelease: %{staticrel}\n"+
						"\n%description static\nStatic\n"+
						"\n%package second\nSummary: Second subpackage\nRelease: %{secondrel}\n"+
						"\n%description second\nSecond\n\n%changelog\n", 1)

				const path = "/working/curl.spec"
				require.NoError(t, fileutils.WriteFile(env.FS(), path, []byte(content), fileperms.PublicFile))

				history := lastRender{}
				if testCase.previous != "" {
					history.spec = "%define oldrel %{autorelease" + testCase.previous + " -p}\n" +
						renderTestSpec("1", "%{oldrel}", "%autochangelog\n")
					if testCase.processed {
						history.spec = "## RPMAUTOSPEC: autorelease, autochangelog\n" + history.spec
					}

					_, repo, commits := testNativeRepoWithCommits(t, []testRepoCommit{{files: map[string][]byte{
						"curl.spec": []byte(history.spec), "changelog": []byte("* Previous downstream entry\n"),
					}}})

					var err error

					history.tree, err = repo.Tree(t.Context(), commits[0])
					require.NoError(t, err)
				}

				autospec := &renderAutospecStub{
					base: "4", uses: func(string) (bool, error) { return true, nil },
					expand: func(string, string) (string, error) { return "0.9.fc43", nil },
				}
				require.NoError(t, prepareLocklessSpec(env.Env, autospec, "/working", "curl", editor, history))
				got, err := fileutils.ReadFile(env.FS(), path)
				require.NoError(t, err)

				want := strings.Replace(content, definition,
					"\t%global\trel\t%{autorelease"+testCase.want+" -e test -p -n}\n", 1)
				want = strings.Replace(want, "%define secondrel %{autorelease -b 2 -e second}\n",
					"%define secondrel %{autorelease"+testCase.second+" -e second}\n", 1)
				assert.Equal(t, want, string(got), "only the referenced autorelease definition may change")
			})
		}
	}
}

func TestRewriteRenderAutorelease_OneLevelOnly(t *testing.T) {
	for _, testCase := range []struct {
		name, definitions, release, want string
		fail                             bool
	}{
		{
			name: "bare reference", definitions: "%define rel %autorelease -b 7\n", release: "%rel",
			want: "%define rel %autorelease -b 9\n",
		},
		{
			name: "conditional reference", definitions: "%global rel %{autorelease -b 7}\n", release: "%{?rel}",
			want: "%global rel %{autorelease -b 9}\n",
		},
		{
			name: "add missing base", definitions: "%global rel %{autorelease -e test}\n", release: "%{rel}",
			want: "%global rel %{autorelease -e test -b 9}\n",
		},
		{name: "not a single macro", definitions: "%global rel %{autorelease -b 7}\n", release: "%{rel}.extra"},
		{
			name: "no recursive lookup", definitions: "%global rel %{other}\n%global other %{autorelease -b 7}\n",
			release: "%{rel}",
		},
		{name: "commented definition", definitions: "# %global rel %{autorelease -b 7}\n", release: "%{rel}"},
		{
			name: "ambiguous definitions", definitions: "%global rel %{autorelease -b 7}\n%global rel 1\n",
			release: "%{rel}", fail: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			const (
				decoy     = "%global unused %{autorelease -b 99}\n"
				changelog = "%global rel %{autorelease -b 88}\n"
			)

			content := testCase.definitions + decoy + renderTestSpec("1", testCase.release, changelog)

			got, err := rewriteRenderAutorelease([]byte(content), autoreleaseBaseUpdate("9", false))
			if testCase.fail {
				require.ErrorContains(t, err, "2 definitions")

				return
			}

			require.NoError(t, err)

			want := content
			if testCase.want != "" {
				want = testCase.want + decoy + renderTestSpec("1", testCase.release, changelog)
			}

			assert.Equal(t, want, string(got))
		})
	}
}

func TestUpdateRenderAutorelease_ErrorLeavesAliasUnchanged(t *testing.T) {
	const content = "%define rel %{autorelease -b invalid}\nName: curl\nVersion: 1\nRelease: %{rel}\n"

	opened, err := spec.OpenSpec(strings.NewReader(content))
	require.NoError(t, err)
	tags, err := singleReleaseTags(opened)
	require.NoError(t, err)
	err = updateRenderAutorelease(opened, tags, func(value string) (string, error) {
		base, _, err := renderAutoreleaseOption(value, "-b")
		require.NoError(t, err)
		_, _, err = parseAutoreleaseBase(base)

		return "", err
	})
	require.ErrorContains(t, err, "at line 1")

	var result bytes.Buffer
	require.NoError(t, opened.Serialize(&result))
	assert.Equal(t, content, result.String())
}
