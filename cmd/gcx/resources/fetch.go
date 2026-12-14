package resources

import (
	"context"
	"io"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/grafana/gcx/internal/resources/remote"
)

type FetchRequest struct {
	Config          config.NamespacedRESTConfig
	Warn            io.Writer
	StopOnError     bool
	ExcludeManaged  bool
	ExcludeReadOnly bool
	// ExcludeClusterScoped leaves cluster-scoped kinds out when no selector
	// is given. See remote.PullRequest.ExcludeClusterScoped.
	ExcludeClusterScoped bool
	ExpectSingleTarget   bool
	Processors           []remote.Processor
	// Limit caps the number of items per resource type. Zero means no limit.
	// Set to 1 for field discovery (--json ?) to avoid full list operations.
	Limit              int64
	IdentityOnlyDelete bool
	// CompleteListing makes whole-type fetches read objects in full. Only
	// `resources pull` sets it.
	CompleteListing bool
}

type FetchResponse struct {
	Resources      resources.Resources
	Filters        resources.Filters
	IsSingleTarget bool
	PullSummary    *remote.OperationSummary
}

func FetchResources(ctx context.Context, opts FetchRequest, args []string) (*FetchResponse, error) {
	return fetchResources(ctx, opts, args, nil)
}

// fetchResources validates resolved filters before pulling when the caller needs
// to reject an operation independently of whether any resources match.
func fetchResources(ctx context.Context, opts FetchRequest, args []string, validateFilters func(resources.Filters) error) (*FetchResponse, error) {
	sels, err := resources.ParseSelectors(args)
	if err != nil {
		return nil, err
	}

	if opts.ExpectSingleTarget && !sels.IsSingleTarget() {
		return nil, gcxerrors.DetailedError{
			Summary: "Invalid resource selector",
			Details: "Expected a resource selector targeting a single resource. Example: dashboard/some-dashboard",
		}
	}

	reg, err := discovery.NewDefaultRegistry(ctx, opts.Config)
	if err != nil {
		return nil, err
	}

	filters, err := reg.MakeFilters(discovery.MakeFiltersOptions{
		Selectors:            sels,
		Warn:                 opts.Warn,
		PreferredVersionOnly: true,
	})
	if err != nil {
		return nil, err
	}

	if validateFilters != nil {
		if err := validateFilters(filters); err != nil {
			return nil, err
		}
	}

	pull, err := remote.NewDefaultPullerWithRegistry(opts.Config, reg)
	if err != nil {
		return nil, err
	}

	res := FetchResponse{
		Filters:        filters,
		IsSingleTarget: sels.IsSingleTarget(),
	}

	req := remote.PullRequest{
		Filters:              filters,
		Resources:            &res.Resources,
		Processors:           opts.Processors,
		ExcludeManaged:       opts.ExcludeManaged,
		StopOnError:          opts.StopOnError || sels.IsSingleTarget(),
		Limit:                opts.Limit,
		IdentityOnlyDelete:   opts.IdentityOnlyDelete,
		ExcludeReadOnly:      opts.ExcludeReadOnly,
		ExcludeClusterScoped: opts.ExcludeClusterScoped,
		CompleteListing:      opts.CompleteListing,
	}

	summary, err := pull.Pull(ctx, req)
	if err != nil {
		return nil, err
	}

	res.PullSummary = summary

	return &res, nil
}
