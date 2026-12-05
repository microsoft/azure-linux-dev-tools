// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/rpm"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileperms"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/git"
)

// rpmautospec treats a commit changing 'changelog' as already represented in that
// file. Include this render's entry when creating or replacing 'changelog'.
func finishAutoreleaseChangelog(
	env *azldev.Env, path string, update *locklessRenderUpdate,
) (changed bool, err error) {
	dir := filepath.Dir(path)
	changelogPath := filepath.Join(dir, "changelog")

	content, err := fileutils.ReadFile(env.FS(), changelogPath)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}

	if err != nil {
		return false, fmt.Errorf("reading prepared 'changelog':\n%w", err)
	}

	if update.history.tree != nil {
		previous, readErr := update.history.tree.ReadFile(env, "changelog")
		if readErr != nil && !errors.Is(readErr, git.ErrPathNotFound) {
			return false, fmt.Errorf("reading committed 'changelog':\n%w", readErr)
		}

		if readErr == nil && bytes.Equal(previous, content) {
			return false, nil
		}
	}

	if env.DryRun() {
		return false, nil
	}

	if err := resolveLocklessMessage(update); err != nil {
		return false, err
	}

	history, err := openRenderNEVRHistory(env, filepath.Dir(dir), filepath.Join(update.repoRoot, update.path))
	if err != nil {
		return false, fmt.Errorf("reading current release changelog history:\n%w", err)
	}

	defer func() {
		err = errors.Join(err, history.Remove())
	}()

	info, err := history.Rendered(dir, filepath.Base(path), "dist %{nil}")
	if err != nil {
		return false, fmt.Errorf("querying current changelog release:\n%w", err)
	}

	entry, err := renderAutoreleaseEntry(env, info, update)
	if err != nil {
		return false, err
	}

	if err := fileutils.WriteFile(env.FS(), changelogPath, append([]byte(entry), content...),
		fileperms.PublicFile); err != nil {
		return false, fmt.Errorf("writing current release 'changelog' entry:\n%w", err)
	}

	return true, nil
}

func renderAutoreleaseEntry(
	env *azldev.Env, info *rpm.SpecInfo, update *locklessRenderUpdate,
) (string, error) {
	identity, err := git.RunInDir(env, env, update.repoRoot, "var", "GIT_AUTHOR_IDENT")
	if err != nil {
		return "", fmt.Errorf("reading current changelog author:\n%w", err)
	}

	end := strings.LastIndex(identity, "> ")
	if end < 0 {
		return "", fmt.Errorf("invalid git author identity %#q", identity)
	}

	fields := strings.Fields(identity[end+2:])
	if len(fields) != 2 { //nolint:mnd // Unix timestamp and timezone offset.
		return "", fmt.Errorf("invalid git author timestamp %#q", identity)
	}

	seconds, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return "", fmt.Errorf("parsing git author timestamp:\n%w", err)
	}

	zone, err := time.Parse("-0700", fields[1])
	if err != nil {
		return "", fmt.Errorf("parsing git author timezone:\n%w", err)
	}

	date := time.Unix(seconds, 0).In(zone.Location()).Format("Mon Jan 02 2006")

	return fmt.Sprintf("* %s %s - %s\n- %s\n\n", date, identity[:end+1], info.Version.String(),
		locklessBumpspecComment(update.message, update.changes)), nil
}
