package kg

import (
	"context"

	"github.com/grafana/gcx/internal/providers"
	kgquery "github.com/grafana/gcx/internal/query/kg"
)

// The production loader must keep satisfying kgquery.RouteLoader; otherwise
// routeOptions silently leaves every command on the app plugin proxy.
var _ kgquery.RouteLoader = (*providers.ConfigLoader)(nil)

// routeOptions returns the client options that route app plugin proxy traffic
// as the current context's config says (see kgquery.WithRouting). A loader
// without config access, such as a test fake or nil, keeps the app plugin
// proxy.
func routeOptions(ctx context.Context, loader RESTConfigLoader) ([]kgquery.Option, error) {
	rl, ok := loader.(kgquery.RouteLoader)
	if !ok {
		return nil, nil
	}
	opt, err := kgquery.WithRouting(ctx, rl)
	if err != nil {
		return nil, err
	}
	return []kgquery.Option{opt}, nil
}
