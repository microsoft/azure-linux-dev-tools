// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sources

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/microsoft/azure-linux-dev-tools/internal/global/opctx"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/prereqs"
)

// SpecFileUsesAutorelease tests the expanded source-package Release by defining
// %autorelease to a request-local marker, following rpmautospec's RPM parser.
func SpecFileUsesAutorelease(ctx context.Context, host opctx.Ctx, specPath string) (bool, error) {
	if host.DryRun() {
		return false, nil
	}

	if err := prereqs.RequireExecutable(host, "rpmspec", nil); err != nil {
		return false, fmt.Errorf("autorelease detection requires host 'rpmspec':\n%w", err)
	}

	dir := filepath.Dir(specPath)
	marker := "azldev_autorelease_" + rand.Text()
	raw := exec.CommandContext(ctx, "rpmspec", "-q", "--srpm",
		"--queryformat", "azldev_release=%{RELEASE}\n",
		"--define", "_sourcedir "+dir, "--define", "_specdir "+dir,
		"--define", "autochangelog %{nil}",
		"--define", "autorelease(e:s:pb:n) "+marker, filepath.Base(specPath))
	raw.Dir = dir

	var stderr bytes.Buffer

	raw.Stderr = &stderr

	cmd, err := host.Command(raw)
	if err != nil {
		return false, fmt.Errorf("creating autorelease detection command:\n%w", err)
	}

	out, err := cmd.RunAndGetOutput(ctx)
	if err != nil {
		return false, fmt.Errorf("detecting autorelease in spec %#q (stderr: %#q):\n%w",
			specPath, stderr.String(), err)
	}

	for line := range strings.SplitSeq(out, "\n") {
		if release, found := strings.CutPrefix(strings.TrimSpace(line), "azldev_release="); found && release != "" {
			return strings.Contains(release, marker), nil
		}
	}

	return false, fmt.Errorf("no Release field in autorelease detection output for spec %#q", specPath)
}

func (p *sourcePreparerImpl) usesAutorelease(ctx context.Context, specPath, release string) (bool, error) {
	if !p.withoutLockfile {
		return ReleaseUsesAutorelease(release), nil
	}

	if p.autoreleaseCtx == nil {
		return false, errors.New("lockless autorelease detection requires a host RPM context")
	}

	return SpecFileUsesAutorelease(ctx, p.autoreleaseCtx, specPath)
}
