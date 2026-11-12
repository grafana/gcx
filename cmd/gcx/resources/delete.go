package resources

import (
	"context"
	"errors"
	"io"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/grafana/gcx/internal/resources/local"
	"github.com/grafana/gcx/internal/resources/remote"
	"github.com/grafana/gcx/internal/shared"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type deleteOpts struct {
	IO                 cmdio.Options
	OnError            OnErrorMode
	Force              bool
	MaxConcurrent      int
	DryRun             bool
	Path               []string
	Yes                bool
	AssumeServerDryRun []string
}

func (opts *deleteOpts) setup(flags *pflag.FlagSet) {
	bindOnErrorFlag(flags, &opts.OnError)
	flags.IntVar(&opts.MaxConcurrent, "max-concurrent", shared.DefaultMaxConcurrency, "Maximum number of concurrent operations")
	flags.BoolVar(&opts.Force, "force", opts.Force, "Delete all resources of the specified resource types")
	flags.BoolVar(&opts.DryRun, "dry-run", opts.DryRun, "If set, the delete operation will be simulated")
	flags.StringSliceVarP(&opts.Path, "path", "p", nil, "Path on disk containing the resources to delete")
	flags.BoolVarP(&opts.Yes, "yes", "y", false, "Auto-approve destructive operations (automatically enables --force)")
	bindAssumeServerDryRunFlag(flags, &opts.AssumeServerDryRun)
	// The delete result is a BatchMutation document through the codec
	// system: the default text codec prints the familiar one-line summary;
	// agent mode and explicit -o json/yaml get the structured document.
	opts.IO.RegisterCustomCodec("text", &mutationSummaryCodec{})
	opts.IO.DefaultFormat("text")
	opts.IO.BindFlags(flags)
}

func (opts *deleteOpts) Validate(args []string) error {
	if opts.MaxConcurrent < 1 {
		return errors.New("max-concurrent must be greater than zero")
	}

	if len(args) == 0 && len(opts.Path) == 0 {
		return errors.New("either --path or resource selectors need to be specified")
	}

	if err := opts.IO.Validate(); err != nil {
		return err
	}

	return opts.OnError.Validate()
}

func deleteCmd(configOpts *cmdconfig.Options) *cobra.Command {
	opts := &deleteOpts{}

	cmd := &cobra.Command{
		Use:   "delete [RESOURCE_SELECTOR]...",
		Args:  cobra.ArbitraryArgs,
		Short: "Delete resources from Grafana",
		Long:  "Delete resources from Grafana by selector or from local files. Use --dry-run to preview changes. Named selectors delete without confirmation. Use --force to delete all resources of a given type (--yes also enables --force).",
		Example: `
	# Delete a single dashboard
	gcx resources delete dashboards/some-dashboard

	# Delete multiple dashboards
	gcx resources delete dashboards/some-dashboard,other-dashboard

	# Delete a dashboard and a folder
	gcx resources delete dashboards/some-dashboard folders/some-folder

	# Delete every dashboard
	gcx resources delete dashboards --force

	# Delete every resource defined in the given directory
	gcx resources delete -p ./unwanted-resources/

	# Delete every dashboard defined in the given directory
	gcx resources delete -p ./unwanted-resources/ dashboard

	# Delete all dashboards with auto-approval
	gcx resources delete dashboards --yes

	# Delete all dashboards using environment variable
	GCX_AUTO_APPROVE=1 gcx resources delete dashboards

	# Provider-backed resources (SLO and Synthetic Monitoring):

	gcx resources delete slo/my-slo-uuid
	gcx resources delete checks.syntheticmonitoring/my-check-uuid

	# Native Grafana alert rules:

	gcx resources delete alertrules/my-rule-uid
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			if err := opts.Validate(args); err != nil {
				return err
			}

			// Apply auto-approval if enabled
			cliOpts, err := config.LoadCLIOptions()
			if err != nil {
				return err
			}

			if (opts.Yes || cliOpts.AutoApprove) && !opts.Force {
				// Diagnostic, not the result — stderr keeps it out of the
				// stdout document (Constitution: stdout is the result).
				cmdio.Info(cmd.ErrOrStderr(), "Auto-approval enabled: automatically setting --force")
				opts.Force = true
			}

			cfg, current, err := configOpts.LoadGrafanaConfigWithContext(ctx)
			if err != nil {
				return err
			}

			sels, err := resources.ParseSelectors(args)
			if err != nil {
				return err
			}

			if !opts.Force && !sels.HasNamedSelectorsOnly() {
				return gcxerrors.DetailedError{
					Summary: "Invalid resource selector",
					Details: "Expected a resource selector targeting named resources only. Example: dashboard/some-dashboard",
					Suggestions: []string{
						"Specify the --force flag to force the deletion.",
					},
				}
			}

			var res resources.Resources
			var fetchSummary *remote.OperationSummary

			// Load resources by selectors only
			if len(opts.Path) == 0 {
				// Provider mutation guards apply regardless of whether the
				// selected definitions can be exported. Check the resolved types
				// before reads so an empty fleet or export failure cannot turn a
				// refused deletion into a successful zero-resource batch.
				fetchRes, err := fetchResources(ctx, FetchRequest{
					Config:             cfg,
					Warn:               cmd.ErrOrStderr(),
					IdentityOnlyDelete: true,
					StopOnError:        opts.OnError.StopOnError(),
					ExcludeReadOnly:    true,
				}, args, func(f resources.Filters) error { return rejectUnsupportedMutation(f, "delete") })
				if err != nil {
					return err
				}

				res = fetchRes.Resources
				fetchSummary = fetchRes.PullSummary
			} else {
				// Load resources from the filesystem
				res = *resources.NewResources()
				if err := loadResourcesFromDirectories(ctx, cfg, &res, opts, sels, cmd.ErrOrStderr()); err != nil {
					return err
				}
			}

			if opts.DryRun {
				cmdio.Info(cmd.ErrOrStderr(), "Dry-run mode enabled")
			}

			// Delete!
			deleter, err := remote.NewDeleter(ctx, cfg,
				dryRunGuardConfig(current, opts.AssumeServerDryRun, cmd.ErrOrStderr()))
			if err != nil {
				return err
			}

			req := remote.DeleteRequest{
				Resources:              &res,
				MaxConcurrency:         opts.MaxConcurrent,
				StopOnError:            opts.OnError.StopOnError(),
				DryRun:                 opts.DryRun,
				ResolveLocalIdentities: len(opts.Path) > 0,
			}

			summary, err := deleter.Delete(ctx, req)
			if summary != nil && fetchSummary != nil {
				for _, failure := range fetchSummary.Failures() {
					summary.RecordFailure(failure.Resource, failure.Error)
				}
			}
			if err != nil {
				if summary != nil {
					// Hard abort: the returned error is the result document
					// (reportError renders it); the progress note is a
					// diagnostic and belongs on stderr.
					cmdio.Warning(cmd.ErrOrStderr(), "%d resources deleted, %d errors (aborted)", summary.SuccessCount(), summary.FailedCount())
				}
				return err
			}

			if fetchSummary != nil {
				for reason, count := range fetchSummary.SkippedReasons() {
					for range count {
						summary.RecordSkipped(reason)
					}
				}
			}
			result := batchMutationFromSummary("deleted", summary, opts.DryRun)
			// The deletion is done and its counts are final; a later rendering
			// or stdout failure does not restore anything.
			captureBatchVolume(result.Summary, result.DryRun, err)

			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}

			if opts.OnError.FailOnErrors() && summary.FailedCount() > 0 {
				// The result document (with enumerated failures) is already
				// on stdout — the typed stderr diagnostic + EmittedError
				// carry exit 4 without a second error document.
				return partialBatchFailure(cmd.ErrOrStderr(), "delete",
					summary.SuccessCount()+summary.FailedCount(), summary.FailedCount())
			}

			return nil
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

// rejectUnsupportedMutation refuses a mutation that a resolved filter does not
// allow. A refusal for a cluster-scoped kind is a usage error, because the
// selector names it.
func rejectUnsupportedMutation(filters resources.Filters, operation string) error {
	for _, filter := range filters {
		if err := adapter.CheckMutation(filter.Descriptor, operation); err != nil {
			return clusterScopedUsageError(err)
		}
	}
	return nil
}

// rejectClusterScoped returns a filter check that refuses operation for every
// cluster-scoped kind that a selector names.
func rejectClusterScoped(operation string) func(resources.Filters) error {
	return func(filters resources.Filters) error {
		for _, filter := range filters {
			if err := resources.CheckClusterScopedOperation(filter.Descriptor, operation); err != nil {
				return clusterScopedUsageError(err)
			}
		}
		return nil
	}
}

// clusterScopedUsageError wraps a ClusterScopedOperationError in a usage error
// (exit 2). Other errors are returned unchanged.
func clusterScopedUsageError(err error) error {
	scopeErr, ok := errors.AsType[*resources.ClusterScopedOperationError](err)
	if !ok {
		return err
	}

	return &gcxerrors.UsageError{
		Message: scopeErr.Error(),
		Cause:   err,
		Suggestions: []string{
			"Read the resources instead: gcx resources get " + scopeErr.Descriptor.Plural,
		},
	}
}

func loadResourcesFromDirectories(ctx context.Context, cfg config.NamespacedRESTConfig, res *resources.Resources, opts *deleteOpts, selectors resources.Selectors, warn io.Writer) error {
	reg, err := discovery.NewDefaultRegistry(ctx, cfg)
	if err != nil {
		return err
	}

	reader := local.FSReader{
		Decoders:           format.Codecs(),
		Warn:               warn,
		MaxConcurrentReads: opts.MaxConcurrent,
		StopOnError:        opts.OnError.StopOnError(),
	}

	filters, err := reg.MakeFilters(discovery.MakeFiltersOptions{
		Selectors: selectors,
		Warn:      warn,
	})
	if err != nil {
		return err
	}

	return reader.Read(ctx, res, filters, opts.Path)
}
