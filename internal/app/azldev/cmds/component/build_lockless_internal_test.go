// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/h2non/gock"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components/components_testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/workdir"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders/fedorasource"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders/sourceproviders_test"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/mock"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/archive"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestDownloadDistGitSources_ConfiguredOrigins(t *testing.T) {
	const (
		filename = "extra-source.tar.gz"
		payload  = "hello world"
		digest   = "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9"
	)

	for _, testCase := range []struct {
		name           string
		manifest       bool
		staleManifest  bool
		disableOrigins bool
		custom         bool
		wantError      string
	}{
		{name: "download with manifest", manifest: true},
		{
			name: "payload differs from committed manifest", manifest: true, staleManifest: true,
			wantError: "does not match the committed 'sources' manifest",
		},
		{name: "download without manifest"},
		{name: "origins disabled", manifest: true, disableOrigins: true, wantError: "disable-origins is enabled"},
		{name: "custom origin dispatched", manifest: true, custom: true, wantError: "generation script"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.Config.LocklessComponents = map[string]bool{"curl": true}
			distro := env.Config.Distros["test-distro"]
			distro.LookasideBaseURI = ""
			distro.DisableOrigins = testCase.disableOrigins
			env.Config.Distros["test-distro"] = distro

			ref := projectconfig.SourceFileReference{
				Filename: filename, Hash: digest, HashType: fileutils.HashTypeSHA256,
				Origin: projectconfig.Origin{Type: projectconfig.OriginTypeURI, Uri: "https://origin.invalid/source"},
			}
			if testCase.custom {
				ref.Origin = projectconfig.Origin{Type: projectconfig.OriginTypeCustom, Script: "/project/generate.sh"}
			}

			env.Config.Components["curl"] = projectconfig.ComponentConfig{
				Name: "curl", SourceFiles: []projectconfig.SourceFileReference{ref},
			}
			dir := "/project/dist-git"
			require.NoError(t, fileutils.MkdirAll(env.FS(), dir))

			if testCase.manifest {
				manifestDigest := digest
				if testCase.staleManifest {
					manifestDigest = strings.Repeat("0", len(digest))
				}

				require.NoError(t, fileutils.WriteFile(env.FS(), filepath.Join(dir, "sources"),
					[]byte("SHA256 ("+filename+") = "+manifestDigest+"\n"), fileperms.PublicFile))
			}

			if testCase.wantError == "" || testCase.staleManifest {
				gock.New("https://origin.invalid").Get("/source").Reply(200).BodyString(payload)
				t.Cleanup(gock.OffAll)
			}

			err := downloadDistGitSources(env.Env, resolveComponents(t, env, "curl")[0], dir, nil)
			if testCase.wantError != "" {
				require.ErrorContains(t, err, testCase.wantError)

				return
			}

			require.NoError(t, err)
			require.True(t, gock.IsDone())

			content, err := fileutils.ReadFile(env.FS(), filepath.Join(dir, filename))
			require.NoError(t, err)
			require.Equal(t, payload, string(content))
		})
	}
}

func TestDownloadDistGitSources_RegeneratesCommittedVendor(t *testing.T) {
	const (
		name   = "vendor.tar.bz2"
		digest = "b94d27b9934d3e08a52e52d7da7dabfac484efe37a5380ee9088f7ace2efcde9"
		dir    = "/project/dist-git"
	)
	for _, testCase := range []struct{ label, manifest, payload, wantErr string }{
		{"matching digest", "SHA256 (" + name + ") = " + digest + "\n", "hello world", ""},
		{"wrong bytes", "SHA256 (" + name + ") = " + digest + "\n", "different", "vendor hash mismatch"},
		{"missing pin", "", "", "missing from committed 'sources' manifest"},
	} {
		t.Run(testCase.label, func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.Config.LocklessComponents = map[string]bool{"app": true}
			env.Config.Components["app"] = projectconfig.ComponentConfig{
				Name: "app", SourceFiles: []projectconfig.SourceFileReference{{
					Filename: name, Origin: projectconfig.Origin{Type: projectconfig.OriginTypeGoVendor},
				}},
			}
			env.CmdFactory.RegisterCommandInSearchPath(mock.MockBinary)

			spec := "Name: app\nSource0: app.tar.gz\nSource1: " + name + "\n%prep\n%setup -q\ntar -xf %{S:1}\n"
			require.NoError(t, fileutils.WriteFile(env.FS(), dir+"/app.spec", []byte(spec), fileperms.PublicFile))

			manifest := testCase.manifest
			if manifest != "" {
				manifest += "SHA256 (app.tar.gz) = " + digest + "\n"
				gock.New("https://example.com").Get("/lookaside/app/app.tar.gz/sha256/" + digest + "/app.tar.gz").
					Reply(200).BodyString("hello world")
				t.Cleanup(gock.OffAll)
			}

			require.NoError(t, fileutils.WriteFile(env.FS(), dir+"/sources", []byte(manifest), fileperms.PublicFile))
			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				require.Contains(t, strings.Join(cmd.Args, " "), "go_vendor_archive")
				require.NotEmpty(t, manifest, "must reject an absent pin before regeneration")

				input, err := fileutils.ReadFile(env.FS(), dir+"/app.tar.gz")
				require.NoError(t, err)
				require.Equal(t, "hello world", string(input))

				settings, err := fileutils.Glob(env.FS(), filepath.Join(env.Env.WorkDir(), "go-vendor/*/output/config.toml"))
				require.NoError(t, err)
				require.Len(t, settings, 1)
				require.NoError(t, fileutils.WriteFile(env.FS(), filepath.Join(filepath.Dir(settings[0]), name),
					[]byte(testCase.payload), fileperms.PublicFile))

				return "", nil
			}

			err := downloadDistGitSources(env.Env, resolveComponents(t, env, "app")[0], dir, nil)
			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)
			} else {
				require.NoError(t, err)
			}

			actual, err := fileutils.ReadFile(env.FS(), dir+"/sources")
			require.NoError(t, err)
			require.Equal(t, manifest, string(actual))

			exists, err := fileutils.Exists(env.FS(), dir+"/"+name)
			require.NoError(t, err)
			require.Equal(t, testCase.wantErr == "", exists)
		})
	}
}

func TestRestoreOverlaidArchives(t *testing.T) {
	const archiveName = "stb.tar.gz"

	ctx := testctx.NewCtx(testctx.WithHostFS())
	staging := t.TempDir()
	writeTreeFile := func(rel string) {
		path := filepath.Join(staging, "stb", rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), fileperms.PublicDir))
		require.NoError(t, os.WriteFile(path, []byte(rel), fileperms.PrivateFile))
	}
	writeTreeFile("stb.h")
	writeTreeFile("tests/oversample.exe")

	upstream := filepath.Join(t.TempDir(), archiveName)
	require.NoError(t, archive.CreateDeterministicArchive(upstream, staging, archive.CompressionGzip))

	ctrl := gomock.NewController(t)
	component := components_testutils.NewMockComponent(ctrl)
	component.EXPECT().GetName().AnyTimes().Return("stb")
	component.EXPECT().GetConfig().AnyTimes().Return(&projectconfig.ComponentConfig{
		SourceFiles: []projectconfig.SourceFileReference{{
			Filename: archiveName, Origin: projectconfig.Origin{Type: projectconfig.OriginTypeOverlay},
		}},
		Overlays: []projectconfig.ComponentOverlay{{
			Type: projectconfig.ComponentOverlayRemoveFile, Archive: archiveName, Filename: "tests/oversample.exe",
		}},
	})

	manager := sourceproviders_test.NewMockSourceManager(ctrl)
	manager.EXPECT().FetchComponent(gomock.Any(), component, gomock.Any(), gomock.Any()).DoAndReturn(
		func(_ context.Context, _ components.Component, dir string, _ ...sourceproviders.FetchComponentOption) error {
			return fileutils.CopyFile(ctx, ctx.FS(), upstream, filepath.Join(dir, archiveName),
				fileutils.CopyFileOptions{})
		})

	dir := filepath.Join(t.TempDir(), "dist-git")
	require.NoError(t, os.MkdirAll(dir, fileperms.PublicDir))

	lines, err := fedorasource.ReadSourcesFile("SHA512 (" + archiveName + ") = 00\n")
	require.NoError(t, err)
	require.NoError(t, restoreOverlaidArchives(ctx, manager, component, dir, lines))

	extracted := t.TempDir()
	require.NoError(t, archive.ExtractAuto(filepath.Join(dir, archiveName), extracted))
	require.FileExists(t, filepath.Join(extracted, "stb", "stb.h"))
	require.NoFileExists(t, filepath.Join(extracted, "stb", "tests", "oversample.exe"))

	entries, err := os.ReadDir(filepath.Dir(dir))
	require.NoError(t, err)
	require.Len(t, entries, 1, "temporary upstream checkout must be removed")

	// An archive already in the dist-git checkout is left alone.
	require.NoError(t, restoreOverlaidArchives(ctx, manager, component, dir, lines))
}

func TestLocklessBuildRejectsSyntheticHistoryFlags(t *testing.T) {
	for _, options := range []ComponentBuildOptions{{WithoutGitRepo: true}, {RPMDevBumpspec: true}} {
		env := testutils.NewTestEnv(t)
		env.Config.LocklessComponents = map[string]bool{"curl": true}
		env.Config.Components["curl"] = projectconfig.ComponentConfig{Name: "curl"}
		comp := resolveComponents(t, env, "curl")[0]
		_, err := BuildComponent(env.Env, comp, nil, &options)
		require.ErrorContains(t, err, "does not support '--without-git' or '--rpmdev-bumpspec'")
	}
}

func TestLocklessBuildUsesDistGitAndCleansUp(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "build failure"}[fail], func(t *testing.T) {
			env := testutils.NewTestEnv(t)
			env.Config.Project.RenderedSpecsDir = "/project/specs"
			env.Config.LocklessComponents = map[string]bool{"curl": true}
			env.Config.Components["curl"] = projectconfig.ComponentConfig{
				Name: "curl",
				Build: projectconfig.ComponentBuildConfig{
					With: []string{"feature"}, Without: []string{"other"},
					Defines:   map[string]string{"dist": ".azl3", "custom": "working-tree-value"},
					Undefines: []string{"dist"},
				},
			}
			env.CmdFactory.RegisterCommandInSearchPath("git")
			env.CmdFactory.RegisterCommandInSearchPath(mock.MockBinary)

			var cloneDir string

			sentinel := errors.New("injected SRPM failure")
			env.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				if cmd.Args[0] != "git" {
					return "/mock/root", nil
				}

				switch cmd.Args[3] {
				case "rev-parse":
					if cmd.Args[4] == "--git-common-dir" {
						return filepath.Join("/project", ".git"), nil
					}

					return "/project", nil
				case "clone":
					cloneDir = cmd.Args[len(cmd.Args)-1]
					require.Equal(t, []string{"--single-branch", "--no-local", "--"}, cmd.Args[4:7])
					require.NoError(t, fileutils.MkdirAll(env.FS(), cloneDir))
				case "filter-repo":
					if slices.Contains(cmd.Args, "--subdirectory-filter") {
						require.Equal(t, "specs/c/curl", cmd.Args[len(cmd.Args)-1])
						require.NoError(t, fileutils.WriteFile(env.FS(), filepath.Join(cloneDir, "curl.spec"),
							[]byte("%{load:%{_sourcedir}/curl.azl.macros}\n"), fileperms.PublicFile))
						require.NoError(t, fileutils.WriteFile(env.FS(), filepath.Join(cloneDir, "curl.azl.macros"),
							[]byte("%custom committed-value\n"), fileperms.PublicFile))
					}
				}

				return "", nil
			}
			built := false
			env.CmdFactory.RunHandler = func(cmd *exec.Cmd) error {
				require.NotContains(t, strings.Join(cmd.Args, " "), "calculate-release")

				if !slices.Contains(cmd.Args, "--buildsrpm") {
					return nil
				}

				built = true

				require.NotContains(t, cmd.Args, "--define")
				require.NotContains(t, cmd.Args, "--with")
				require.NotContains(t, cmd.Args, "--without")
				require.Contains(t, strings.Join(cmd.Args, " "), "--enable-plugin rpmautospec")
				require.Equal(t, cloneDir, cmd.Args[slices.Index(cmd.Args, "--sources")+1])
				macros, err := fileutils.ReadFile(env.FS(), filepath.Join(cloneDir, "curl.azl.macros"))
				require.NoError(t, err)
				require.Equal(t, "%custom committed-value\n", string(macros))

				if fail {
					return sentinel
				}

				out := cmd.Args[slices.Index(cmd.Args, "--resultdir")+1]

				return fileutils.WriteFile(env.FS(), filepath.Join(out, "curl.src.rpm"), []byte("srpm"), fileperms.PublicFile)
			}
			factory, err := workdir.NewFactory(env.FS(), env.Env.WorkDir(), env.Env.ConstructionTime())
			require.NoError(t, err)
			comp := resolveComponents(t, env, "curl")[0]

			results, err := BuildComponent(env.Env, comp, factory, &ComponentBuildOptions{SourcePackageOnly: true})
			if fail {
				require.ErrorIs(t, err, sentinel)
			} else {
				require.NoError(t, err)
				require.Len(t, results.SRPMPaths, 1)
			}

			require.True(t, built)

			exists, err := fileutils.Exists(env.FS(), cloneDir)
			require.NoError(t, err)
			require.False(t, exists)
		})
	}
}
