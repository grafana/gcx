package resources

import (
	"errors"
	"io"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	"github.com/grafana/gcx/internal/format"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/grafana/gcx/internal/resources/local"
	"github.com/grafana/gcx/internal/resources/remote"
	"github.com/grafana/gcx/internal/shared"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type validateOpts struct {
	IO cmdio.Options

	Paths              []string
	MaxConcurrent      int
	OnError            OnErrorMode
	AssumeServerDryRun []string
}

func (opts *validateOpts) setup(flags *pflag.FlagSet) {
	opts.IO.RegisterCustomCodec("text", &validationTableCodec{})
	opts.IO.DefaultFormat("text")

	opts.IO.BindFlags(flags)

	flags.StringSliceVarP(&opts.Paths, "path", "p", []string{defaultResourcesPath}, "Paths on disk from which to read the resources.")
	flags.IntVar(&opts.MaxConcurrent, "max-concurrent", shared.DefaultMaxConcurrency, "Maximum number of concurrent operations")
	bindOnErrorFlag(flags, &opts.OnError)
	bindAssumeServerDryRunFlag(flags, &opts.AssumeServerDryRun)
}

func (opts *validateOpts) Validate() error {
	if len(opts.Paths) == 0 {
		return errors.New("at least one path is required")
	}

	if opts.MaxConcurrent < 1 {
		return errors.New("max-concurrent must be greater than zero")
	}

	return opts.OnError.Validate()
}

func validateCmd(configOpts *cmdconfig.Options) *cobra.Command {
	opts := &validateOpts{}

	cmd := &cobra.Command{
		Use:   "validate [RESOURCE_SELECTOR]...",
		Args:  cobra.ArbitraryArgs,
		Short: "Validate local resources against a Grafana instance",
		Long:  `Validate local resource files against a remote Grafana instance. Requires a live connection to Grafana for server-side validation. Reads resources from disk and reports validation errors per resource.`,
		Example: `
	# Validate all resources in the default directory
	gcx resources validate

	# Validate a single resource kind
	gcx resources validate dashboards

	# Validate a multiple resource kinds
	gcx resources validate dashboards folders

	# Displaying validation results as YAML
	gcx resources validate -o yaml

	# Displaying validation results as JSON
	gcx resources validate -o json
`,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()

			if err := opts.Validate(); err != nil {
				return err
			}

			cfg, current, err := configOpts.LoadGrafanaConfigWithContext(ctx)
			if err != nil {
				return err
			}

			sels, err := resources.ParseSelectors(args)
			if err != nil {
				return err
			}

			reg, err := discovery.NewDefaultRegistry(ctx, cfg)
			if err != nil {
				return err
			}

			filters, err := reg.MakeFilters(discovery.MakeFiltersOptions{
				Selectors: sels,
				Warn:      cmd.ErrOrStderr(),
			})
			if err != nil {
				return err
			}

			reader := local.FSReader{
				Decoders:           format.Codecs(),
				Warn:               cmd.ErrOrStderr(),
				MaxConcurrentReads: opts.MaxConcurrent,
				StopOnError:        opts.OnError.StopOnError(),
			}

			resourcesList := resources.NewResources()

			if err := reader.Read(ctx, resourcesList, filters, opts.Paths); err != nil {
				return err
			}

			pusher, err := remote.NewDefaultPusher(ctx, cfg,
				dryRunGuardConfig(current, opts.AssumeServerDryRun, cmd.ErrOrStderr()))
			if err != nil {
				return err
			}

			// The push also records a dry-run plan (what would be created or
			// updated). validate does not report it, so the plan is ignored.
			req := remote.PushRequest{
				Resources:        resourcesList,
				MaxConcurrency:   opts.MaxConcurrent,
				StopOnError:      opts.OnError.StopOnError(),
				DryRun:           true,
				NoPushFailureLog: true,
			}

			summary, err := pusher.Push(ctx, req)
			reportOperationWarnings(cmd.ErrOrStderr(), summary)
			if err != nil {
				return err
			}

			// Always dry-run: the request above sets DryRun unconditionally,
			// so validate's volume is never "resources managed". The counts come
			// from the completed validation pass, which is the operation here;
			// validate's own JSON document reports only failures and skips, so
			// the success count is deliberately not read back from the output.
			captureBatchVolume(summaryCounts(summary), true, err)

			if err := reportValidation(cmd.OutOrStdout(), opts.IO, summary); err != nil {
				return err
			}

			if opts.OnError.FailOnErrors() && summary.FailedCount() > 0 {
				// The validation document (with per-file failures) is already
				// on stdout — the typed stderr diagnostic + EmittedError
				// carry the exit code without letting reportError append a
				// second error document.
				return partialBatchFailure(cmd.ErrOrStderr(), "validate",
					summary.SuccessCount()+summary.FailedCount(), summary.FailedCount())
			}

			return nil
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

// reportValidation prints the validation outcome. Resources whose API can't do server-side
// dry-run are reported as skipped (not falsely "valid"), and the skipped count shows in every
// output mode, including the JSON/YAML that agents read.
func reportValidation(w io.Writer, ioOpts cmdio.Options, summary *remote.OperationSummary) error {
	if ioOpts.OutputFormat != "text" {
		return encodeValidationSummary(w, ioOpts, summary)
	}
	return reportValidationText(w, ioOpts, summary)
}

func reportOperationWarnings(w io.Writer, summary *remote.OperationSummary) {
	if summary == nil {
		return
	}
	for _, warning := range summary.Warnings() {
		cmdio.Warning(w, "%s", warning)
	}
}

func reportValidationText(w io.Writer, ioOpts cmdio.Options, summary *remote.OperationSummary) error {
	skipped := summary.SkippedCount()

	if summary.FailedCount() == 0 {
		if skipped > 0 {
			cmdio.Warning(w, "%d resources validated, %d skipped (server-side dry-run unsupported, not verified)", summary.SuccessCount(), skipped)
		} else {
			cmdio.Success(w, "No errors found.")
		}
		return nil
	}

	if err := ioOpts.Encode(w, summary); err != nil {
		return err
	}
	if skipped > 0 {
		cmdio.Warning(w, "%d resources skipped (server-side dry-run unsupported, not verified)", skipped)
	}
	return nil
}

func encodeValidationSummary(w io.Writer, ioOpts cmdio.Options, summary *remote.OperationSummary) error {
	printableSummary := struct {
		Failures []map[string]string `json:"failures" yaml:"failures"`
		Skipped  int                 `json:"skipped" yaml:"skipped"`
	}{
		Failures: make([]map[string]string, 0),
		Skipped:  summary.SkippedCount(),
	}

	for _, failure := range summary.Failures() {
		file := ""
		if failure.Resource != nil {
			file = failure.Resource.SourcePath()
		}
		printableSummary.Failures = append(printableSummary.Failures, map[string]string{
			"file":  file,
			"error": failure.Error.Error(),
		})
	}

	return ioOpts.Encode(w, printableSummary)
}

type validationTableCodec struct{}

func (c *validationTableCodec) Format() format.Format {
	return "text"
}

func (c *validationTableCodec) Encode(output io.Writer, input any) error {
	//nolint:forcetypeassert
	summary := input.(*remote.OperationSummary)

	t := style.NewTable("FILE", "ERROR")
	for _, failure := range summary.Failures() {
		file := ""
		if failure.Resource != nil {
			file = failure.Resource.SourcePath()
		}
		t.Row(file, failure.Error.Error())
	}

	return t.Render(output)
}

func (c *validationTableCodec) Decode(io.Reader, any) error {
	return errors.New("codec does not support decoding")
}
