// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sources

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components/components_testutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/projectconfig"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders/fedorasource"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders/sourceproviders_test"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/mock"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
)

func TestGoVendorSourcePreparation(t *testing.T) {
	const (
		newSource    = "new"
		skipOverlays = "skip overlays"
	)
	for _, mode := range []string{
		newSource, "expected hash", "mismatch", "collision", "diff", skipOverlays,
	} {
		t.Run(mode, func(t *testing.T) {
			ctx := newMockProcessorTestCtx()
			ctrl := gomock.NewController(t)
			comp := components_testutils.NewMockComponent(ctrl)
			manager := sourceproviders_test.NewMockSourceManager(ctrl)

			ref := projectconfig.SourceFileReference{Origin: projectconfig.Origin{
				Type: projectconfig.OriginTypeGoVendor, ConfigFile: "/project/vendor.toml",
			}}

			ref.Filename = "vendor.tar.bz2"
			if mode != newSource && mode != "collision" {
				ref.ReplaceUpstream, ref.ReplaceReason = true, "regenerate dependencies"
			}

			if mode == "mismatch" {
				ref.Hash, ref.HashType = strings.Repeat("a", 128), fileutils.HashTypeSHA512
			}

			const payload = "regenerated vendor"
			if mode == "expected hash" {
				require.NoError(t, fileutils.WriteFile(ctx.FS(), "/expected", []byte(payload), fileperms.PublicFile))
				hash, err := fileutils.ComputeFileHash(ctx.FS(), fileutils.HashTypeSHA256, "/expected")
				require.NoError(t, err)

				ref.Hash = hash
				ref.HashType = fileutils.HashTypeSHA256
			}

			config := &projectconfig.ComponentConfig{SourceFiles: []projectconfig.SourceFileReference{ref}}

			const upstreamArchive = "app.tar.gz"

			upstreamEntry := fedorasource.FormatSourcesEntry(upstreamArchive, fileutils.HashTypeSHA256, strings.Repeat("c", 64))
			if mode == skipOverlays {
				config.SourceFiles = append(config.SourceFiles, projectconfig.SourceFileReference{
					Filename: upstreamArchive, Hash: strings.Repeat("d", 64), HashType: fileutils.HashTypeSHA256,
					Origin: projectconfig.Origin{Type: projectconfig.OriginTypeOverlay}, ReplaceUpstream: true,
					ReplaceReason: "track the patched archive",
				})
			}

			comp.EXPECT().GetName().AnyTimes().Return("app")
			comp.EXPECT().GetConfig().AnyTimes().Return(config)
			require.NoError(t, fileutils.WriteFile(ctx.FS(), "/project/vendor.toml", []byte(""), fileperms.PublicFile))

			input := strings.Join([]string{
				"Name: app", "Version: 1", "Release: 1", "License: MIT",
				"Source0: app.tar.gz", "Source5: vendor.tar.bz2", "Source8: %{name}-vendor.toml", "%description", "App", "%prep",
				"%setup -q", "tar -xf %{S:5}", "%build", "make build", "%install", "make install",
				"%go_vendor_license_install -c %{S:8}", "%files", "/usr/bin/app", "",
			}, "\n")
			if mode == newSource {
				input = strings.ReplaceAll(input, "Source5: vendor.tar.bz2\n", "")
				input = strings.ReplaceAll(input, "tar -xf %{S:5}\n", "")
			}

			manager.EXPECT().FetchComponent(gomock.Any(), comp, gomock.Any(), gomock.Any()).DoAndReturn(
				func(_ context.Context, _ any, directory string, options ...sourceproviders.FetchComponentOption) error {
					var fetch sourceproviders.FetchComponentOptions
					for _, option := range options {
						option(&fetch)
					}

					assert.True(t, fetch.PreserveGitDir)
					assert.False(t, fetch.SkipLookaside)

					files := map[string]string{"app.spec": input, "app.tar.gz": "source", ".git/HEAD": "history"}
					if mode != newSource {
						files["vendor.tar.bz2"] = "old vendor"
						files["sources"] = fedorasource.FormatSourcesEntry("vendor.tar.bz2", fileutils.HashTypeSHA512,
							strings.Repeat("a", 128)) + "\n"
					}

					if mode == skipOverlays {
						files["sources"] = upstreamEntry + "\n" + files["sources"]
					}

					for name, content := range files {
						require.NoError(t, fileutils.WriteFile(ctx.FS(), filepath.Join(directory, name),
							[]byte(content), fileperms.PublicFile))
					}

					return nil
				})
			manager.EXPECT().FetchFiles(gomock.Any(), comp, gomock.Any()).Return(nil)

			ctx.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				assert.Contains(t, strings.Join(cmd.Args, " "), "go_vendor_archive create")

				matches, err := fileutils.Glob(ctx.FS(), "/project/build/vendor/azldev-vendor-*/output/config.toml")
				require.NoError(t, err)
				require.Len(t, matches, 1)
				assert.NotContains(t, matches[0], "*")
				directory := filepath.Dir(matches[0])
				prep, err := fileutils.ReadFile(ctx.FS(), filepath.Join(filepath.Dir(directory), "sources", "app.spec"))
				require.NoError(t, err)
				assert.NotContains(t, string(prep), "tar -xf %{S:5}")
				assert.NotContains(t, string(prep), "Source5:")

				history, err := fileutils.ReadFile(ctx.FS(), filepath.Join(filepath.Dir(directory), "sources", ".git", "HEAD"))
				require.NoError(t, err)
				assert.Equal(t, "history", string(history))

				require.NoError(t, fileutils.WriteFile(ctx.FS(), filepath.Join(directory, ref.Filename),
					[]byte(payload), fileperms.PublicFile))

				return "", nil
			}
			preparer, err := NewPreparer(manager, ctx.FS(), ctx, ctx, func(p *sourcePreparerImpl) {
				p.generationRunner = func() (*mock.Runner, error) {
					return mock.NewRunner(ctx, "/mock.cfg").WithBaseDir("/project/build/vendor"), nil
				}
			})
			require.NoError(t, err)

			if mode == "diff" {
				require.NoError(t, fileutils.MkdirAll(ctx.FS(), "/output"))
				diff, err := preparer.DiffSources(ctx, comp, "/output")
				require.NoError(t, err)
				assert.Contains(t, diff.String(), "vendor.tar.bz2")
				assert.NotContains(t, diff.String(), ".git/HEAD")

				return
			}

			err = preparer.PrepareSources(ctx, comp, "/output", mode != skipOverlays)
			if mode == "mismatch" || mode == "collision" {
				require.Error(t, err)

				data, readErr := fileutils.ReadFile(ctx.FS(), "/output/vendor.tar.bz2")
				require.NoError(t, readErr)
				assert.Equal(t, "old vendor", string(data))

				return
			}

			require.NoError(t, err)
			spec, err := fileutils.ReadFile(ctx.FS(), "/output/app.spec")
			require.NoError(t, err)
			assert.True(t, strings.HasSuffix(string(spec), input), "private prep edits must not change the published spec body")

			data, err := fileutils.ReadFile(ctx.FS(), "/output/vendor.tar.bz2")
			require.NoError(t, err)
			assert.Equal(t, payload, string(data))

			manifest, err := fileutils.ReadFile(ctx.FS(), "/output/sources")
			require.NoError(t, err)

			algorithm := ref.HashType
			if algorithm == "" {
				algorithm = fileutils.HashTypeSHA512
			}

			hash, err := fileutils.ComputeFileHash(ctx.FS(), algorithm, "/output/vendor.tar.bz2")
			require.NoError(t, err)
			assert.Contains(t, string(manifest), fedorasource.FormatSourcesEntry("vendor.tar.bz2", algorithm, hash))

			if mode == skipOverlays {
				assert.Equal(t, upstreamEntry+"\n"+fedorasource.FormatSourcesEntry(ref.Filename, algorithm, hash)+"\n",
					string(manifest))
			}

			exists, err := fileutils.Exists(ctx.FS(), "/output/.git")
			require.NoError(t, err)
			assert.False(t, exists)
			assert.Equal(t, ref, config.SourceFiles[0], "runtime output must not mutate declarative inputs")
		})
	}
}

func TestSkipSourcesUsesVendorPin(t *testing.T) {
	ctx := newMockProcessorTestCtx()
	comp := components_testutils.NewMockComponent(gomock.NewController(t))
	comp.EXPECT().GetName().AnyTimes().Return("app")

	ref := projectconfig.SourceFileReference{
		Filename: "app-2-vendor.tar.gz", Origin: projectconfig.Origin{Type: projectconfig.OriginTypeGoVendor},
	}
	config := &projectconfig.ComponentConfig{SourceFiles: []projectconfig.SourceFileReference{ref}}
	comp.EXPECT().GetConfig().AnyTimes().Return(config)

	manager := sourceproviders_test.NewMockSourceManager(gomock.NewController(t))
	manager.EXPECT().FetchComponent(gomock.Any(), comp, "/staged", gomock.Any()).AnyTimes().DoAndReturn(
		func(_ context.Context, _ components.Component, _ string, opts ...sourceproviders.FetchComponentOption) error {
			var fetch sourceproviders.FetchComponentOptions
			for _, opt := range opts {
				opt(&fetch)
			}

			require.True(t, fetch.SkipLookaside)

			return nil
		})
	preparer, err := NewPreparer(manager, ctx.FS(), ctx, ctx, WithSkipLookaside())
	require.NoError(t, err)
	require.NoError(t, fileutils.WriteFile(ctx.FS(), "/staged/app.spec",
		[]byte("Name: app\nSource7: app-2-vendor.tar.gz\n%prep\ntar -xf %{S:7}\n"), fileperms.PublicFile))

	err = preparer.PrepareSources(ctx, comp, "/staged", true)
	require.ErrorContains(t, err, "run 'component prepare-sources'")

	pin := strings.Repeat("b", 128)
	config.SourceFiles[0].HashType, config.SourceFiles[0].Hash = fileutils.HashTypeSHA512, pin
	entry := fedorasource.FormatSourcesEntry("app-2-vendor.tar.gz", fileutils.HashTypeSHA512, strings.Repeat("a", 128))
	require.NoError(t, fileutils.WriteFile(ctx.FS(), "/staged/sources", []byte(entry+"\n"), fileperms.PublicFile))

	err = preparer.PrepareSources(ctx, comp, "/staged", true)
	require.ErrorContains(t, err, "conflicts")

	config.SourceFiles[0].ReplaceUpstream, config.SourceFiles[0].ReplaceReason = true, "regenerate dependencies"
	err = preparer.PrepareSources(ctx, comp, "/staged", true)
	require.NoError(t, err)
	manifest, err := fileutils.ReadFile(ctx.FS(), "/staged/sources")
	require.NoError(t, err)

	want := fedorasource.FormatSourcesEntry("app-2-vendor.tar.gz", fileutils.HashTypeSHA512, pin)
	assert.Equal(t, want+"\n", string(manifest))

	exists, err := fileutils.Exists(ctx.FS(), "/staged/"+ref.Filename)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestVendorSettings(t *testing.T) {
	fs := newMockProcessorTestCtx().FS()
	for path, content := range map[string]string{
		"/project/explicit.toml": "# explicit", "/project/empty.toml": "", "/project/bad.toml": "invalid toml",
		"/sources/native.toml": "# upstream", "/sources/go-vendor-tools.toml": "# fallback",
	} {
		require.NoError(t, fileutils.WriteFile(fs, path, []byte(content), fileperms.PublicFile))
	}

	preparer := &sourcePreparerImpl{fs: fs}

	for _, testCase := range []struct{ label, dir, sidecar, explicit, want, wantErr string }{
		{"explicit overrides upstream", "/sources", "native.toml", "/project/explicit.toml", "# explicit", ""},
		{"empty overrides upstream", "/sources", "native.toml", "/project/empty.toml", "", ""},
		{"upstream overrides fallback", "/sources", "native.toml", "", "# upstream", ""},
		{"fallback", "/sources", "", "", "# fallback", ""},
		{"tool defaults", "/empty", "", "", "", ""},
		{"missing explicit", "/sources", "", "/project/missing.toml", "", "reading Go vendor configuration"},
		{"invalid explicit", "/sources", "", "/project/bad.toml", "", "parsing Go vendor configuration"},
	} {
		t.Run(testCase.label, func(t *testing.T) {
			origin := projectconfig.Origin{ConfigFile: testCase.explicit}

			got, err := preparer.vendorSettings(testCase.dir, testCase.sidecar, origin)
			if testCase.wantErr != "" {
				require.ErrorContains(t, err, testCase.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, testCase.want, got)
		})
	}
}

func TestVendorFingerprintUsesDeclaredInputs(t *testing.T) {
	declared := &projectconfig.ComponentConfig{SourceFiles: []projectconfig.SourceFileReference{
		{Filename: "other.tar.gz"},
		{Filename: "vendor.tar.bz2", Origin: projectconfig.Origin{Type: projectconfig.OriginTypeGoVendor}},
	}}
	effective := *declared
	effective.SourceFiles = append([]projectconfig.SourceFileReference(nil), declared.SourceFiles...)
	effective.SourceFiles[0].Hash = "resolved"
	effective.SourceFiles[1].Hash = "generated"
	restored := sourceFingerprintConfig(declared, effective.SourceFiles)
	assert.Equal(t, effective.SourceFiles[0], restored.SourceFiles[0], "resolved download hash is an input")
	assert.Equal(t, declared.SourceFiles[1], restored.SourceFiles[1], "generated vendor hash is not an input")
}

func TestDryRunVendorFingerprintPreservesSourceOrder(t *testing.T) {
	vendor := projectconfig.SourceFileReference{
		Filename: "vendor.tar.bz2",
		Origin:   projectconfig.Origin{Type: projectconfig.OriginTypeGoVendor},
	}

	download := projectconfig.SourceFileReference{
		Filename: "other.tar.gz",
		Hash:     strings.Repeat("a", 64), HashType: fileutils.HashTypeSHA256,
		Origin: projectconfig.Origin{Type: projectconfig.OriginTypeURI},
	}
	for _, refs := range [][]projectconfig.SourceFileReference{{vendor, download}, {download, vendor}} {
		t.Run(refs[0].Filename, func(t *testing.T) {
			ctx := newMockProcessorTestCtx()
			ctx.DryRunValue = true
			comp := components_testutils.NewMockComponent(gomock.NewController(t))
			comp.EXPECT().GetConfig().AnyTimes().Return(&projectconfig.ComponentConfig{SourceFiles: refs})
			comp.EXPECT().GetName().AnyTimes().Return("app")
			require.NoError(t, fileutils.WriteFile(ctx.FS(), "/out/app.spec", []byte("Name: app\n"), fileperms.PublicFile))
			p := &sourcePreparerImpl{fs: ctx.FS(), dryRunnable: ctx, eventListener: ctx}

			_, fingerprint, err := p.prepareSourceArtifacts(ctx, comp, "/out", nil, true, true)
			require.NoError(t, err)
			assert.Equal(t, refs, fingerprint.SourceFiles)

			data, err := fileutils.ReadFile(ctx.FS(), "/out/sources")
			require.NoError(t, err)

			expected := fedorasource.FormatSourcesEntry(download.Filename, download.HashType, download.Hash)
			assert.Equal(t, expected+"\n", string(data))
		})
	}
}
