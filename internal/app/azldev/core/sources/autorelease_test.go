// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sources_test

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/global/testctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/prereqs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSpecFileUsesAutorelease(t *testing.T) {
	queryErr := errors.New("RPM parsing failed")
	for _, testCase := range []struct {
		name, output string
		want         bool
		queryErr     error
		wantError    string
	}{
		{name: "expanded alias", output: "azldev_release=TOKEN", want: true},
		{name: "release contains marker", output: "azldev_release=1.TOKEN.extra", want: true},
		{name: "static release", output: "azldev_release=7.fc43"},
		{name: "marker in diagnostics only", output: "warning: TOKEN\nazldev_release=7"},
		{name: "missing release", output: "warning: no result", wantError: "no Release field"},
		{name: "query fails", queryErr: queryErr, wantError: "detecting autorelease"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			ctx := testctx.NewCtx()
			ctx.CmdFactory.RegisterCommandInSearchPath("rpmspec")
			ctx.CmdFactory.RunAndGetOutputHandler = func(cmd *exec.Cmd) (string, error) {
				assert.Equal(t, "/specs", cmd.Dir)
				assert.Equal(t, "rpmspec", cmd.Args[0])
				assert.Equal(t, "curl.spec", cmd.Args[len(cmd.Args)-1])
				assert.True(t, slices.Contains(cmd.Args, "--srpm"))
				assert.Contains(t, cmd.Args, "_sourcedir /specs")
				assert.Contains(t, cmd.Args, "_specdir /specs")
				assert.Contains(t, cmd.Args, "autochangelog %{nil}")

				for _, arg := range cmd.Args {
					if marker, found := strings.CutPrefix(arg, "autorelease(e:s:pb:n) "); found {
						require.NotEmpty(t, marker)

						return strings.ReplaceAll(testCase.output, "TOKEN", marker), testCase.queryErr
					}
				}

				t.Fatal("missing autorelease marker definition")

				return "", nil
			}

			uses, err := sources.SpecFileUsesAutorelease(t.Context(), ctx, "/specs/curl.spec")
			if testCase.wantError != "" {
				require.ErrorContains(t, err, testCase.wantError)

				if testCase.queryErr != nil {
					require.ErrorIs(t, err, testCase.queryErr)
				}
			} else {
				require.NoError(t, err)
				assert.Equal(t, testCase.want, uses)
			}
		})
	}
}

func TestSpecFileUsesAutoreleaseMissingRPM(t *testing.T) {
	_, err := sources.SpecFileUsesAutorelease(t.Context(), testctx.NewCtx(), "/specs/curl.spec")
	require.ErrorIs(t, err, prereqs.ErrMissingExecutable)
}
