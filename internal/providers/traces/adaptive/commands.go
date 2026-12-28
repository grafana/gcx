package traces

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	auth "github.com/grafana/gcx/internal/auth/adaptive"
	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// Commands returns the traces command group for the adaptive provider.
func Commands(loader *providers.ConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "traces",
		Short: "Manage Adaptive Traces resources.",
	}
	h := &tracesHelper{loader: loader}
	cmd.AddCommand(h.policiesCommand())
	cmd.AddCommand(h.recommendationsCommand())
	cmd.AddCommand(h.configCommand())
	return cmd
}

type tracesHelper struct {
	loader *providers.ConfigLoader
}

// mutationTextCodec is the human "text" codec for the adaptive traces
// mutation commands (recommendations apply/dismiss, policies delete): those
// commands have always reported outcomes as styled prose on stderr and
// printed NOTHING on stdout, so the text codec keeps the default human
// stdout byte-identical (empty) while agent mode and explicit -o json/yaml
// get the structured mutation document.
type mutationTextCodec struct{}

func (c *mutationTextCodec) Format() format.Format { return "text" }

func (c *mutationTextCodec) Encode(_ io.Writer, v any) error {
	switch v.(type) {
	case cmdio.SingleMutation, cmdio.BatchMutation:
		return nil
	default:
		return fmt.Errorf("adaptive-traces: mutation text codec: expected mutation result, got %T", v)
	}
}

func (c *mutationTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

func (h *tracesHelper) newClient(ctx context.Context) (*Client, error) {
	signalAuth, err := auth.ResolveSignalAuth(ctx, h.loader, "traces")
	if err != nil {
		return nil, err
	}
	return NewClient(signalAuth.BaseURL, signalAuth.TenantID, signalAuth.APIToken, signalAuth.HTTPClient), nil
}

func (h *tracesHelper) newPolicyCRUD(ctx context.Context) (*adapter.TypedCRUD[Policy], error) {
	crud, _, err := NewPolicyTypedCRUD(ctx, h.loader)
	return crud, err
}

func (h *tracesHelper) recommendationsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recommendations",
		Short: "Manage Adaptive Traces recommendations.",
	}
	cmd.AddCommand(
		h.recommendationsListCommand(),
		h.recommendationsApplyCommand(),
		h.recommendationsDismissCommand(),
	)
	return cmd
}

// ---------------------------------------------------------------------------
// recommendations list
// ---------------------------------------------------------------------------

type recommendationsListOpts struct {
	IO cmdio.Options
}

func (o *recommendationsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, RecommendationTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func (h *tracesHelper) recommendationsListCommand() *cobra.Command {
	opts := &recommendationsListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Adaptive Traces recommendations.",
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			client, err := h.newClient(ctx)
			if err != nil {
				return err
			}

			recs, err := client.ListRecommendations(ctx)
			if err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), recs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func RecommendationTable() cmdio.Table[Recommendation] {
	return cmdio.Table[Recommendation]{
		Columns: []cmdio.Column[Recommendation]{
			{Header: "ID", Content: func(r Recommendation) string { return r.ID }},
			{Header: "MESSAGE", Content: func(r Recommendation) string { return r.Message }},
			{Header: "TAGS", Content: func(r Recommendation) string { return strings.Join(r.Tags, ",") }},
			{Header: "APPLIED", Content: func(r Recommendation) string { return strconv.FormatBool(r.Applied) }},
			{Header: "DISMISSED", Content: func(r Recommendation) string { return strconv.FormatBool(r.Dismissed) }},
			{Header: "STALE", Content: func(r Recommendation) string { return strconv.FormatBool(r.Stale) }},
			{Header: "CREATED AT", Content: func(r Recommendation) string { return r.CreatedAt }},
			{Header: "ACTIONS", Visible: cmdio.WideOnly, Content: func(r Recommendation) string { return strconv.Itoa(len(r.Actions)) }},
		},
	}
}

// ---------------------------------------------------------------------------
// recommendations apply
// ---------------------------------------------------------------------------

type recommendationsApplyOpts struct {
	IO     cmdio.Options
	DryRun bool
	Force  bool
}

func (o *recommendationsApplyOpts) setup(flags *pflag.FlagSet) {
	// The apply result is a SingleMutation document through the codec
	// system: the text codec preserves the historical human stdout (empty —
	// outcomes are stderr prose); agent mode and explicit -o json/yaml get
	// the structured document.
	o.IO.RegisterCustomCodec("text", &mutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.DryRun, "dry-run", false, "Preview what would be applied without making changes")
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
}

func (o *recommendationsApplyOpts) Validate() error {
	return o.IO.Validate()
}

//nolint:dupl // apply and dismiss are distinct commands with identical structure.
func (h *tracesHelper) recommendationsApplyCommand() *cobra.Command {
	opts := &recommendationsApplyOpts{}
	cmd := &cobra.Command{
		Use:   "apply <id>",
		Short: "Apply an Adaptive Traces recommendation.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			id := args[0]
			result := cmdio.NewSingleMutation("applied", cmdio.MutationTarget{Kind: "recommendation", ID: id})

			if opts.DryRun {
				cmdio.Info(cmd.ErrOrStderr(), "[dry-run] Would apply recommendation %q", id)
				result.DryRun = true
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}

			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Apply recommendation %q?", id))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			ctx := cmd.Context()

			client, err := h.newClient(ctx)
			if err != nil {
				return err
			}

			if err := client.ApplyRecommendation(ctx, id); err != nil {
				return err
			}

			cmdio.Success(cmd.ErrOrStderr(), "Applied recommendation %q", id)
			changed := true
			result.Changed = &changed
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// recommendations dismiss
// ---------------------------------------------------------------------------

type recommendationsDismissOpts struct {
	IO     cmdio.Options
	DryRun bool
	Force  bool
}

func (o *recommendationsDismissOpts) setup(flags *pflag.FlagSet) {
	// The dismiss result is a SingleMutation document through the codec
	// system: the text codec preserves the historical human stdout (empty —
	// outcomes are stderr prose); agent mode and explicit -o json/yaml get
	// the structured document.
	o.IO.RegisterCustomCodec("text", &mutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.DryRun, "dry-run", false, "Preview what would be dismissed without making changes")
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
}

func (o *recommendationsDismissOpts) Validate() error {
	return o.IO.Validate()
}

//nolint:dupl // dismiss and apply are distinct commands with identical structure.
func (h *tracesHelper) recommendationsDismissCommand() *cobra.Command {
	opts := &recommendationsDismissOpts{}
	cmd := &cobra.Command{
		Use:   "dismiss <id>",
		Short: "Dismiss an Adaptive Traces recommendation.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			id := args[0]
			result := cmdio.NewSingleMutation("dismissed", cmdio.MutationTarget{Kind: "recommendation", ID: id})

			if opts.DryRun {
				cmdio.Info(cmd.ErrOrStderr(), "[dry-run] Would dismiss recommendation %q", id)
				result.DryRun = true
				return opts.IO.Encode(cmd.OutOrStdout(), result)
			}

			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Dismiss recommendation %q?", id))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			ctx := cmd.Context()

			client, err := h.newClient(ctx)
			if err != nil {
				return err
			}

			if err := client.DismissRecommendation(ctx, id); err != nil {
				return err
			}

			cmdio.Success(cmd.ErrOrStderr(), "Dismissed recommendation %q", id)
			changed := true
			result.Changed = &changed
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ===========================================================================
// policies
// ===========================================================================

func (h *tracesHelper) policiesCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "policies",
		Short: "Manage Adaptive Traces sampling policies.",
	}
	cmd.AddCommand(
		h.policiesListCommand(),
		h.policiesGetCommand(),
		h.policiesCreateCommand(),
		h.policiesUpdateCommand(),
		h.policiesDeleteCommand(),
	)
	return cmd
}

// ---------------------------------------------------------------------------
// policies list
// ---------------------------------------------------------------------------

type policiesListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *policiesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, PolicyTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of policies to return (0 for no limit)")
}

func (h *tracesHelper) policiesListCommand() *cobra.Command {
	opts := &policiesListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Adaptive Traces sampling policies.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			crud, err := h.newPolicyCRUD(ctx)
			if err != nil {
				return err
			}

			typedObjs, err := crud.List(ctx, opts.Limit)
			if err != nil {
				return err
			}

			policies := make([]Policy, len(typedObjs))
			for i := range typedObjs {
				policies[i] = typedObjs[i].Spec
			}

			return opts.IO.Encode(cmd.OutOrStdout(), policies)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func PolicyTable() cmdio.Table[Policy] {
	return cmdio.Table[Policy]{
		Columns: []cmdio.Column[Policy]{
			{Header: "ID", Content: func(r Policy) string { return r.ID }},
			{Header: "NAME", Content: func(r Policy) string { return r.Name }},
			{Header: "TYPE", Content: func(r Policy) string { return r.Type }},
			{Header: "EXPIRES AT", Content: func(r Policy) string { return r.ExpiresAt }},
			{Header: "CREATED BY", Visible: cmdio.WideOnly, Content: func(r Policy) string { return r.VersionCreatedBy }},
			{Header: "CREATED AT", Visible: cmdio.WideOnly, Content: func(r Policy) string { return r.VersionCreatedAt }},
		},
	}
}

// ---------------------------------------------------------------------------
// policies get
// ---------------------------------------------------------------------------

type policiesGetOpts struct {
	IO cmdio.Options
}

func (o *policiesGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func (h *tracesHelper) policiesGetCommand() *cobra.Command {
	opts := &policiesGetOpts{}
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get an Adaptive Traces sampling policy by ID.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			crud, err := h.newPolicyCRUD(ctx)
			if err != nil {
				return err
			}

			typedObj, err := crud.Get(ctx, args[0])
			if err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), &typedObj.Spec)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// policies create / update (shared opts)
// ---------------------------------------------------------------------------

type policyFileOpts struct {
	IO   cmdio.Options
	File string
}

func (o *policyFileOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the policy definition (use - for stdin)")
}

func (o *policyFileOpts) Validate() error {
	if o.File == "" {
		return errors.New("--filename/-f is required")
	}
	return nil
}

func (h *tracesHelper) policiesCreateCommand() *cobra.Command {
	opts := &policyFileOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create an Adaptive Traces sampling policy from a file.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			policy, err := readPolicyFromFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return err
			}

			crud, err := h.newPolicyCRUD(ctx)
			if err != nil {
				return err
			}

			typedObj := &adapter.TypedObject[Policy]{Spec: *policy}
			created, err := crud.Create(ctx, typedObj)
			if err != nil {
				return err
			}

			cmdio.Success(cmd.ErrOrStderr(), "Created policy %q (id=%s)", created.Spec.Name, created.Spec.ID)
			return opts.IO.Encode(cmd.OutOrStdout(), &created.Spec)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func (h *tracesHelper) policiesUpdateCommand() *cobra.Command {
	opts := &policyFileOpts{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update an Adaptive Traces sampling policy by ID.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			policy, err := readPolicyFromFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return err
			}

			crud, err := h.newPolicyCRUD(ctx)
			if err != nil {
				return err
			}

			typedObj := &adapter.TypedObject[Policy]{Spec: *policy}
			updated, err := crud.Update(ctx, args[0], typedObj)
			if err != nil {
				return err
			}

			cmdio.Success(cmd.ErrOrStderr(), "Updated policy %q (id=%s)", updated.Spec.Name, updated.Spec.ID)
			return opts.IO.Encode(cmd.OutOrStdout(), &updated.Spec)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// policies delete
// ---------------------------------------------------------------------------

type policiesDeleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *policiesDeleteOpts) setup(flags *pflag.FlagSet) {
	// The delete result is a BatchMutation document through the codec
	// system: the text codec preserves the historical human stdout (empty —
	// per-policy outcomes are stderr prose); agent mode and explicit -o
	// json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &mutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
}

func (o *policiesDeleteOpts) Validate() error {
	return o.IO.Validate()
}

func (h *tracesHelper) policiesDeleteCommand() *cobra.Command {
	opts := &policiesDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <id>...",
		Short: "Delete one or more Adaptive Traces sampling policies.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete %d policy(ies)?", len(args)))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			ctx := cmd.Context()

			crud, err := h.newPolicyCRUD(ctx)
			if err != nil {
				return err
			}

			result := cmdio.NewBatchMutation("deleted")
			var errs []error
			for _, id := range args {
				if err := crud.Delete(ctx, id); err != nil {
					cmdio.Error(cmd.ErrOrStderr(), "Failed to delete policy %q: %v", id, err)
					result.Summary.Failed++
					result.Failures = append(result.Failures, cmdio.MutationFailure{
						Target: cmdio.MutationTarget{Kind: "policy", ID: id},
						Error:  err.Error(),
					})
					errs = append(errs, fmt.Errorf("deleting policy %q: %w", id, err))
				} else {
					cmdio.Success(cmd.ErrOrStderr(), "Deleted policy %q", id)
					result.Summary.Succeeded++
				}
			}

			if result.Summary.Failed > 0 && result.Summary.Succeeded == 0 {
				// Total failure: nothing was deleted, so a success-shaped
				// batch document would be misleading. Keep the classified
				// single-error path — stdout must carry exactly one value
				// (the reporter's error document).
				return errors.Join(errs...)
			}

			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}

			if result.Summary.Failed > 0 {
				// Partial failure: the result document (with enumerated
				// failures) is already on stdout — EmittedError carries
				// exit 4 without a second error document.
				return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure,
					gcxerrors.NewPartialFailureError("delete", len(args), result.Summary.Failed))
			}
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// maxPolicyFileSize is the maximum size of a policy file (10 MB).
const maxPolicyFileSize = 10 << 20

// readPolicyFromFile reads and decodes a Policy from a file path or stdin ("-").
func readPolicyFromFile(filePath string, stdin io.Reader) (*Policy, error) {
	var reader io.Reader
	if filePath == "-" {
		reader = stdin
	} else {
		f, err := os.Open(filePath)
		if err != nil {
			return nil, fmt.Errorf("opening file %s: %w", filePath, err)
		}
		defer f.Close()
		reader = f
	}

	return ReadPolicyFromReader(reader)
}

// ReadPolicyFromReader decodes a Policy from an io.Reader (YAML or JSON). Exported for testing.
func ReadPolicyFromReader(reader io.Reader) (*Policy, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maxPolicyFileSize))
	if err != nil {
		return nil, fmt.Errorf("reading input: %w", err)
	}

	var policy Policy
	yamlCodec := format.NewYAMLCodec()
	if err := yamlCodec.Decode(strings.NewReader(string(data)), &policy); err != nil {
		return nil, fmt.Errorf("decoding input: %w", err)
	}

	return &policy, nil
}

// ===========================================================================
// config (singleton)
// ===========================================================================

func (h *tracesHelper) configCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Manage the Adaptive Traces tenant configuration.",
	}
	cmd.AddCommand(
		h.configGetCommand(),
		h.configUpdateCommand(),
	)
	return cmd
}

// ---------------------------------------------------------------------------
// config get
// ---------------------------------------------------------------------------

type configGetOpts struct {
	IO cmdio.Options
}

func (o *configGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func (o *configGetOpts) Validate() error {
	return o.IO.Validate()
}

func (h *tracesHelper) configGetCommand() *cobra.Command {
	opts := &configGetOpts{}
	cmd := &cobra.Command{
		Use:   "get",
		Short: "Get the Adaptive Traces tenant configuration.",
		Long: "Get the Adaptive Traces tenant configuration document. Human output defaults to YAML " +
			"so you can edit it and pass it back to `gcx traces adaptive config update`. Fields " +
			"pass through as the API returns them, including fields this gcx version does not know.",
		Example: `  # Show the tenant configuration
  gcx traces adaptive config get

  # Save the configuration to a file for editing
  gcx traces adaptive config get -o yaml > config.yaml

  # Return the configuration as JSON
  gcx traces adaptive config get -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			client, err := h.newClient(ctx)
			if err != nil {
				return err
			}

			cfg, err := client.GetConfig(ctx)
			if err != nil {
				return explainConfigError("get config", err)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), cfg)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// config update
// ---------------------------------------------------------------------------

type configUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *configUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &configUpdateTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the full configuration document (use - for stdin)")
}

func (o *configUpdateOpts) Validate(cmd *cobra.Command) error {
	if o.File == "" {
		return gcxerrors.NewCommandUsageError(cmd, "--filename/-f is required (use - to read from stdin)", nil)
	}
	return o.IO.Validate()
}

func (h *tracesHelper) configUpdateCommand() *cobra.Command {
	opts := &configUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Replace the Adaptive Traces tenant configuration from a file.",
		Long: "Replace the Adaptive Traces tenant configuration with the document in --filename. " +
			"Every writable field missing from the file is reset to its default, so run `gcx traces " +
			"adaptive config get -o yaml` first, edit the result, and pass the complete document back. " +
			"The API ignores fields it does not know, so a misspelled field resets the real one, and it " +
			"ignores read-only fields such as anomaly_rate_limit_bytes_per_sec and head_sampling. The " +
			"command does not prompt and has no --dry-run preview.",
		Example: `  # Replace the configuration with an edited copy of the current one
  gcx traces adaptive config get -o yaml > config.yaml
  gcx traces adaptive config update -f config.yaml

  # Read the replacement document from stdin
  cat config.yaml | gcx traces adaptive config update -f -

  # Return the update result as JSON
  gcx traces adaptive config update -f config.yaml -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}

			cfg, err := readConfigFromFile(opts.File, cmd.InOrStdin())
			if err != nil {
				return err
			}

			ctx := cmd.Context()

			client, err := h.newClient(ctx)
			if err != nil {
				return err
			}

			if err := client.UpdateConfig(ctx, cfg); err != nil {
				return explainConfigError("update config", err)
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "config"})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// explainConfigError adds recovery steps to the API's 404 for a stack that has
// no Adaptive Traces tenant. Other errors pass through unchanged.
func explainConfigError(operation string, err error) error {
	if !errors.Is(err, errTenantNotFound) {
		return err
	}
	return &gcxerrors.DetailedError{
		Summary: gcxerrors.SummaryResourceNotFound,
		Details: operation + ": the Adaptive Traces API has no tenant for this stack, which usually " +
			"means Adaptive Traces is not set up for it (HTTP 404)",
		Suggestions: []string{
			"Check that the current context targets the intended stack: gcx config view",
			"Set up Adaptive Traces for the stack in Grafana Cloud, then retry",
		},
		DocsLink: docs.AdaptiveTraces,
		Parent:   err,
	}
}

// configUpdateTextCodec renders the human summary of a config update on stdout.
// Agent mode and explicit -o json/yaml encode the SingleMutation instead.
type configUpdateTextCodec struct{}

func (c *configUpdateTextCodec) Format() format.Format { return "text" }

func (c *configUpdateTextCodec) Encode(w io.Writer, v any) error {
	if _, ok := v.(cmdio.SingleMutation); !ok {
		return fmt.Errorf("adaptive-traces: config update text codec: expected mutation result, got %T", v)
	}
	cmdio.Success(w, "Updated Adaptive Traces tenant configuration")
	return nil
}

func (c *configUpdateTextCodec) Decode(_ io.Reader, _ any) error {
	return errors.New("text format does not support decoding")
}

// maxConfigFileSize is the maximum size of a config file (512 KiB). The config
// document holds a sampling percentage, feature flags, and a list of
// user-defined condition rules — generous headroom for ~1.5k–2k condition
// entries while still rejecting accidentally-piped large payloads early.
const maxConfigFileSize = 512 << 10

// errEmptyConfigPayload names the recovery for an update with no document:
// start from the current configuration instead of sending nothing.
var errEmptyConfigPayload = errors.New("config payload is empty; save the current document with " +
	"`gcx traces adaptive config get -o yaml > config.yaml`, edit it, and pass it with -f")

func readConfigFromFile(filePath string, stdin io.Reader) (Config, error) {
	source := filePath
	var reader io.Reader
	if filePath == "-" {
		source = "stdin"
		reader = stdin
	} else {
		f, err := os.Open(filePath)
		if err != nil {
			return nil, fmt.Errorf("opening file %s: %w", filePath, err)
		}
		defer f.Close()
		reader = f
	}

	cfg, err := ReadConfigFromReader(reader)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return cfg, nil
}

// ReadConfigFromReader decodes a Config from an io.Reader (YAML or JSON). Exported for testing.
func ReadConfigFromReader(reader io.Reader) (Config, error) {
	// Read one byte past the cap so an oversized payload fails instead of being
	// truncated: a cut-off document can still parse as valid YAML, and sending
	// it would drop every field past the cut.
	data, err := io.ReadAll(io.LimitReader(reader, maxConfigFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("reading input: %w", err)
	}
	if len(data) > maxConfigFileSize {
		return nil, fmt.Errorf("config payload exceeds the %d KiB limit", maxConfigFileSize>>10)
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errEmptyConfigPayload
	}

	// `config get` writes YAML through encoding/json, which prints small and
	// large floats with an exponent (1e-07). Promote those back to numbers so a
	// get-edit-update round trip does not turn them into strings, as the
	// resource manifest reader does for unstructured documents.
	//
	// The strict YAML codec rejects every document that is not a mapping,
	// including a bare null, so a successful decode always yields a non-nil map.
	var cfg Config
	yamlCodec := &format.YAMLCodec{PromoteExponentFloats: true}
	if err := yamlCodec.Decode(bytes.NewReader(data), &cfg); err != nil {
		// A document holding only comments or `---` has no body to decode.
		if errors.Is(err, io.EOF) {
			return nil, errEmptyConfigPayload
		}
		return nil, fmt.Errorf("decoding input: %w", err)
	}
	return cfg, nil
}
