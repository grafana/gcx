// Package descriptor provides shared dashboard resource descriptor resolution.
package descriptor

import (
	"context"
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/discovery"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Group is the API group of the dashboard resource.
const Group = "dashboard.grafana.app"

// errNotServed reports a dashboard API version the server does not serve.
var errNotServed = errors.New("server does not support dashboards resource")

// Resolve resolves the Kubernetes resource descriptor for the dashboard
// resource using the given REST config and optional API version override.
//
// When apiVersion is non-empty it is parsed directly into a GroupVersion, and
// the selector is constructed with that specific version so discovery returns
// exactly that descriptor.
//
// When apiVersion is empty, discovery resolves the preferred version.
func Resolve(ctx context.Context, cfg config.NamespacedRESTConfig, apiVersion string) (resources.Descriptor, error) {
	reg, err := discovery.NewDefaultRegistry(ctx, cfg)
	if err != nil {
		return resources.Descriptor{}, fmt.Errorf("discovery failed: %w", err)
	}
	return lookup(reg, apiVersion)
}

// ResolveForManifest resolves the descriptor a dashboard manifest is sent to.
//
// An explicit apiVersion (the --api-version flag) wins and is resolved as by
// Resolve. Otherwise manifestAPIVersion, the manifest's own apiVersion, is
// used when it names a version of the dashboard group that the server serves,
// because the server rejects a manifest sent to a different version. When the
// manifest has no dashboard apiVersion, or the server does not serve it, the
// server's preferred version is used.
func ResolveForManifest(ctx context.Context, cfg config.NamespacedRESTConfig, apiVersion, manifestAPIVersion string) (resources.Descriptor, error) {
	reg, err := discovery.NewDefaultRegistry(ctx, cfg)
	if err != nil {
		return resources.Descriptor{}, fmt.Errorf("discovery failed: %w", err)
	}
	if apiVersion != "" {
		return lookup(reg, apiVersion)
	}
	if gv, ok := ManifestGroupVersion(manifestAPIVersion); ok {
		desc, err := lookup(reg, gv.String())
		if !isNotServed(err) {
			return desc, err
		}
	}
	return lookup(reg, "")
}

// ManifestGroupVersion parses a manifest's apiVersion and reports whether it
// names a version of the dashboard group.
func ManifestGroupVersion(apiVersion string) (schema.GroupVersion, bool) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil || gv.Group != Group || gv.Version == "" {
		return schema.GroupVersion{}, false
	}
	return gv, true
}

func isNotServed(err error) bool {
	var unsupported *resources.UnsupportedResourceError
	return errors.As(err, &unsupported) || errors.Is(err, errNotServed)
}

func lookup(reg *discovery.Registry, apiVersion string) (resources.Descriptor, error) {
	selector := resources.Selector{
		Type:             resources.FilterTypeAll,
		GroupVersionKind: resources.PartialGVK{Resource: "dashboards"},
	}
	if apiVersion != "" {
		// Parse group/version (e.g. "dashboard.grafana.app/v1" or "v1").
		gv, parseErr := schema.ParseGroupVersion(apiVersion)
		if parseErr != nil {
			return resources.Descriptor{}, fmt.Errorf("invalid --api-version %q: %w", apiVersion, parseErr)
		}
		if gv.Version == "" {
			return resources.Descriptor{}, fmt.Errorf("invalid --api-version %q: version must not be empty", apiVersion)
		}
		selector.GroupVersionKind.Group = gv.Group
		selector.GroupVersionKind.Version = gv.Version
	}

	filters, err := reg.MakeFilters(discovery.MakeFiltersOptions{
		Selectors:            resources.Selectors{selector},
		PreferredVersionOnly: true,
	})
	if err != nil {
		if apiVersion == "" {
			return resources.Descriptor{}, fmt.Errorf("no api-version specified, server does not expose the dashboards resource: %w", err)
		}
		return resources.Descriptor{}, fmt.Errorf("server does not support dashboards resource (api-version: %q): %w", apiVersion, err)
	}

	if len(filters) == 0 {
		if apiVersion == "" {
			return resources.Descriptor{}, errors.New("no api-version specified, server does not expose the dashboards resource")
		}
		return resources.Descriptor{}, fmt.Errorf("%w (api-version: %q)", errNotServed, apiVersion)
	}

	return filters[0].Descriptor, nil
}
