// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package spec_test

import (
	"strings"
	"testing"

	"github.com/microsoft/azure-linux-dev-tools/internal/rpm/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func vendorSpec() string {
	return strings.Join([]string{
		"Name: app", "Version: 1", "Release: 1", "License: MIT",
		"Source0: app.tar.gz", "Source5: app-1-vendor.tar.bz2", "Source8: go-vendor-tools.toml",
		"%description", "App", "%prep", "%autosetup -p1",
		"tar -xf %{S:5}", "sed -i s/old/new/ go.mod",
		"%build", "make build", "%install", "%go_vendor_license_install -c %{S:8}",
		"%files", "/usr/bin/app", "",
	}, "\n")
}

func TestPrepareVendorSource(t *testing.T) {
	input := vendorSpec()
	plan, err := spec.PrepareVendorSource([]byte(input), "app-1-vendor.tar.bz2", true)
	require.NoError(t, err)
	assert.Equal(t, "go-vendor-tools.toml", plan.ConfigName)
	assert.NotContains(t, string(plan.Spec), "Source5:")
	assert.NotContains(t, string(plan.Spec), "tar -xf %{S:5}")
	assert.Contains(t, string(plan.Spec), "Source0: app.tar.gz")
	assert.Contains(t, string(plan.Spec), "sed -i s/old/new/ go.mod")
}

func TestPrepareVendorSourceChecksLiteralArchiveExtraction(t *testing.T) {
	const filename = "app-1-vendor.tar.bz2"

	for _, line := range []string{
		"tar -xf %{_sourcedir}/" + filename,
		`tar -xf "%{_sourcedir}/` + filename + `" # dependencies`,
	} {
		input := strings.Replace(vendorSpec(), "tar -xf %{S:5}", line, 1)
		_, err := spec.PrepareVendorSource([]byte(input), filename, true)
		require.ErrorContains(t, err, "use 'tar -xf %{SOURCE5}' in a spec overlay")
	}

	const unrelated = "tar -xf %{_sourcedir}/app-1-vendor.tar.bz2.extras"

	input := strings.Replace(vendorSpec(), "tar -xf %{S:5}", unrelated+"\ntar -xf %{S:5}", 1)
	plan, err := spec.PrepareVendorSource([]byte(input), filename, true)
	require.NoError(t, err)
	assert.Contains(t, string(plan.Spec), unrelated)
}

func TestPrepareVendorSourceRejectsAmbiguity(t *testing.T) {
	for name, input := range map[string]string{
		"missing prep":      strings.ReplaceAll(vendorSpec(), "%prep", "%check"),
		"multiple":          strings.ReplaceAll(vendorSpec(), "tar -xf %{S:5}", "tar -xf %{S:5}\ntar -xf %{S:8}"),
		"secondary":         strings.ReplaceAll(vendorSpec(), "%autosetup -p1", "%autosetup -a 5"),
		"conditional":       strings.ReplaceAll(vendorSpec(), "tar -xf %{S:5}", "%if 1\ntar -xf %{S:5}\n%endif"),
		"flags":             strings.ReplaceAll(vendorSpec(), "tar -xf", "tar -xjf"),
		"opaque prep macro": strings.ReplaceAll(vendorSpec(), "%autosetup -p1", "%unpack_secondary"),
		"braced prep macro": strings.ReplaceAll(vendorSpec(), "%autosetup -p1", "%{unpack_secondary}"),
		"missing source":    strings.ReplaceAll(vendorSpec(), "%{S:5}", "%{S:6}"),
		"conditional source": strings.ReplaceAll(vendorSpec(), "Source5: app-1-vendor.tar.bz2",
			"%if 1\nSource5: app-1-vendor.tar.bz2\n%endif"),
		"duplicate source": strings.ReplaceAll(vendorSpec(), "Source5:", "Source0:"),
		"config macro":     strings.ReplaceAll(vendorSpec(), "go-vendor-tools.toml", "%{name}.toml"),
		"conflicting config": strings.ReplaceAll(vendorSpec(), "%files",
			"%go_vendor_license_check -c %{S:1}\n%files"),
	} {
		t.Run(name, func(t *testing.T) {
			_, err := spec.PrepareVendorSource([]byte(input), "app-1-vendor.tar.bz2", true)
			require.Error(t, err)
		})
	}

	for _, name := range []string{"", "../outside.tar.gz", "%{name}.tar.gz", "bad\nname"} {
		_, err := spec.PrepareVendorSource([]byte(vendorSpec()), name, true)
		require.Error(t, err)
	}

	_, err := spec.PrepareVendorSource([]byte(vendorSpec()), "different.tar.bz2", true)
	require.ErrorContains(t, err, "does not match")

	input := strings.ReplaceAll(vendorSpec(), "Source5: app-1-vendor.tar.bz2",
		"Source5: app-%{version}-%{release}-vendor.tar.bz2")
	_, err = spec.PrepareVendorSource([]byte(input), "app-1-1-vendor.tar.bz2", true)
	require.ErrorContains(t, err, "vendor Source5 must use a literal filename")
}
