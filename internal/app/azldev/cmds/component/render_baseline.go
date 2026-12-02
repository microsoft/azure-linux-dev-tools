// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/components"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/fileutils"
	"github.com/microsoft/azure-linux-dev-tools/internal/utils/git"
)

// snapshotRenderBaseline checks out selected output from HEAD through a private
// index. Git writes the files directly, preserving symlinks without buffering
// the rendered tree's contents in memory or touching the project's index.
func snapshotRenderBaseline(
	env *azldev.Env, stagingDir, outputDir string, names []string, includeOrphans bool,
) (string, error) {
	baseline := filepath.Join(stagingDir, "committed-output")
	if env.DryRun() {
		return baseline, nil
	}

	root, tree, err := committedRenderTree(env, outputDir)
	if err != nil {
		return "", err
	}

	if tree == nil {
		return baseline, nil
	}

	if err := fileutils.MkdirAll(env.FS(), baseline); err != nil {
		return "", fmt.Errorf("creating committed render baseline:\n%w", err)
	}

	if len(names) > 0 {
		if err := checkoutRenderBaseline(env, root, tree, stagingDir, baseline, names); err != nil {
			return "", err
		}
	}

	if includeOrphans {
		if err := snapshotRenderDirectories(env, root, tree.Hash(), baseline); err != nil {
			return "", err
		}
	}

	return baseline, nil
}

func checkoutRenderBaseline(
	env *azldev.Env, root string, tree *git.Tree, stagingDir, baseline string, names []string,
) error {
	args := []string{"--literal-pathspecs", "ls-tree", "-r", "-z", "--name-only", tree.Hash(), "--"}

	for _, name := range names {
		path, err := components.RenderedSpecDir(".", name)
		if err != nil {
			return fmt.Errorf("locating committed component output:\n%w", err)
		}

		args = append(args, filepath.ToSlash(path))
	}

	files, err := git.RunInDir(env, env, root, args...)
	if err != nil {
		return fmt.Errorf("listing committed rendered files:\n%w", err)
	}

	index := filepath.Join(stagingDir, "committed-output.index")
	if err := runRenderBaselineGit(env, root, index, "", "read-tree", tree.Hash()); err != nil {
		return fmt.Errorf("creating committed render directory:\n%w", err)
	}

	if err := runRenderBaselineGit(env, root, index, files,
		"checkout-index", "-z", "--stdin", "--prefix="+baseline+string(filepath.Separator)); err != nil {
		return err
	}

	return nil
}

func snapshotRenderDirectories(env *azldev.Env, root, tree, baseline string) error {
	dirs, err := git.RunInDir(env, env, root, "ls-tree", "-r", "-d", "-z", "--name-only", tree)
	if err != nil {
		return fmt.Errorf("listing committed rendered directories:\n%w", err)
	}

	for _, path := range strings.Split(dirs, "\x00") {
		parts := strings.Split(path, "/")
		if len(parts) == 2 && len(parts[0]) == 1 {
			if err := fileutils.MkdirAll(env.FS(), filepath.Join(baseline, filepath.FromSlash(path))); err != nil {
				return fmt.Errorf("creating committed render directory:\n%w", err)
			}
		}
	}

	return nil
}

func committedRenderTree(env *azldev.Env, outputDir string) (root string, tree *git.Tree, err error) {
	repo, root, err := openRenderRepo(env)
	if err != nil {
		return "", nil, err
	}

	relative, err := filepath.Rel(root, outputDir)
	if err != nil {
		return "", nil, fmt.Errorf("locating rendered output within the repository:\n%w", err)
	}

	if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return root, nil, nil
	}

	head, err := repo.Head(env)
	if err != nil {
		return "", nil, fmt.Errorf("reading committed render baseline:\n%w", err)
	}

	if head == "" {
		return root, nil, nil
	}

	tree, err = repo.Tree(env, head)
	if err != nil {
		return "", nil, fmt.Errorf("reading committed render tree:\n%w", err)
	}

	tree, err = tree.Subtree(env, relative)
	if errors.Is(err, git.ErrPathNotFound) {
		return root, nil, nil
	}

	if err != nil {
		return "", nil, fmt.Errorf("reading committed rendered output:\n%w", err)
	}

	return root, tree, nil
}

func prepareRenderWithBaseline(
	env *azldev.Env, processor *sources.MockProcessor, comps []components.Component,
	stagingDir string, options *RenderOptions, results []*RenderResult,
) ([]*preparedComponent, error) {
	var names []string

	for _, comp := range comps {
		if env.ComponentWithoutLockfile(comp.GetName()) {
			names = append(names, comp.GetName())
		}
	}

	options.baselineDir = ""
	if len(names) > 0 || (options.CleanStale && len(env.Config().LocklessComponents) > 0) {
		var err error

		options.baselineDir, err = snapshotRenderBaseline(env, stagingDir, options.OutputDir, names, options.CleanStale)
		if err != nil {
			return nil, fmt.Errorf("snapshotting committed rendered output:\n%w", err)
		}
	}

	prepared := parallelPrepare(env, processor, comps, stagingDir, options, results)
	for _, prep := range prepared {
		if prep.lockless {
			prep.baselineDir, _ = components.RenderedSpecDir(options.baselineDir, prep.comp.GetName())
		}
	}

	return prepared, nil
}

func (prep *preparedComponent) comparisonDir() string {
	if prep.lockless {
		return prep.baselineDir
	}

	return prep.compOutputDir
}

func finalizeRenderResults(
	env *azldev.Env, options *RenderOptions, prepared []*preparedComponent, results []*RenderResult,
) {
	writeFailureMarkers(env.FS(), results, options.Force, options.CheckOnly)
	finalizeLocklessRenders(env, prepared, results, options.CheckOnly)
	sortRenderResults(results)
}

func runRenderBaselineGit(env *azldev.Env, root, index, stdin string, args ...string) error {
	raw := exec.CommandContext(env, "git", append([]string{
		"-C", root,
		"-c", "core.sparseCheckout=false",
	}, args...)...)
	raw.Env = append(os.Environ(), "GIT_INDEX_FILE="+index)
	raw.Stdin = strings.NewReader(stdin)

	var stderr bytes.Buffer

	raw.Stderr = &stderr

	cmd, err := env.Command(raw)
	if err != nil {
		return fmt.Errorf("creating committed render checkout command:\n%w", err)
	}

	if err := cmd.Run(env); err != nil {
		return fmt.Errorf("checking out committed rendered output (stderr: %#q):\n%w", stderr.String(), err)
	}

	return nil
}
