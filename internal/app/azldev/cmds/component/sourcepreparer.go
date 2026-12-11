// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package component

import (
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev"
	"github.com/microsoft/azure-linux-dev-tools/internal/app/azldev/core/sources"
	"github.com/microsoft/azure-linux-dev-tools/internal/providers/sourceproviders"
)

//nolint:gochecknoglobals // Replaced by isolated command tests to observe constructed source preparers.
var constructSourcePreparer = sources.NewPreparer

func newSourcePreparer(
	env *azldev.Env, manager sourceproviders.SourceManager,
	mockOpts map[string]string, options ...sources.PreparerOption,
) (sources.SourcePreparer, error) {
	options = append(options, sources.WithGenerationEnv(env, mockOpts))

	return constructSourcePreparer(manager, env.FS(), env, env, options...)
}
