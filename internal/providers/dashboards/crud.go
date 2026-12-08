package dashboards

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/grafana/gcx/internal/config"
	coredashboards "github.com/grafana/gcx/internal/dashboards"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/grafanameta"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/dashboards/descriptor"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/dynamic"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// GrafanaConfigLoader is the subset of providers.ConfigLoader used by CRUD commands.
// Defined as a local interface so commands can be tested with a stub.
type GrafanaConfigLoader interface {
	LoadGrafanaConfig(ctx context.Context) (config.NamespacedRESTConfig, error)
}

// DashboardMutationClient is the subset of dynamic.NamespacedClient used by
// the mutation commands (create, update, delete). Defined as a local
// interface so the commands can be tested with a fake client and no real
// K8s connectivity (same seam as versions.DashboardVersionsClient).
type DashboardMutationClient interface {
	Create(ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions) (*unstructured.Unstructured, error)
	Update(ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error)
	Delete(ctx context.Context, desc resources.Descriptor, name string, opts metav1.DeleteOptions) error
}

// mutationDeps holds either a real config loader (production path) or a
// pre-built client+descriptor (test path). Tests set client+desc; production
// sets loader.
type mutationDeps struct {
	loader GrafanaConfigLoader

	// Test overrides: if client is non-nil, client+desc are used directly
	// and loader is never called.
	client DashboardMutationClient
	desc   resources.Descriptor

	// draftMode, when set, replaces reading the org's draft mode setting.
	draftMode func(ctx context.Context) bool
}

// draftModeEnabled reports whether the org's draft mode is on, reading the
// setting through client. A client that cannot read it reports off.
func (d *mutationDeps) draftModeEnabled(ctx context.Context, client DashboardMutationClient) bool {
	if d.draftMode != nil {
		return d.draftMode(ctx)
	}
	getter, ok := client.(coredashboards.LifecycleSettingGetter)
	if !ok {
		return false
	}
	return coredashboards.DraftModeEnabled(ctx, getter)
}

// resolve returns a client and descriptor, either from the pre-built test
// overrides or by calling descriptor.Resolve + dynamic.NewDefaultNamespacedClient.
func (d *mutationDeps) resolve(ctx context.Context, apiVersion string) (DashboardMutationClient, resources.Descriptor, error) {
	if d.client != nil {
		return d.client, d.desc, nil
	}

	cfg, err := d.loader.LoadGrafanaConfig(ctx)
	if err != nil {
		return nil, resources.Descriptor{}, err
	}

	desc, err := descriptor.Resolve(ctx, cfg, apiVersion)
	if err != nil {
		return nil, resources.Descriptor{}, err
	}

	client, err := dynamic.NewDefaultNamespacedClient(cfg)
	if err != nil {
		return nil, resources.Descriptor{}, err
	}

	return client, desc, nil
}

// singleMutationTextCodec is the human "text" codec for SingleMutation values
// produced by the dashboard mutation commands. It renders exactly the
// one-line receipt these commands have always printed
// ("✔ dashboard %q created|updated|deleted"), so default human stdout stays
// byte-identical to the pre-codec output. Agent mode (agents codec) and
// explicit -o json/yaml get the structured document instead.
type singleMutationTextCodec struct{}

func (c *singleMutationTextCodec) Format() format.Format { return "text" }

func (c *singleMutationTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *singleMutationTextCodec) Encode(w io.Writer, value any) error {
	result, ok := value.(cmdio.SingleMutation)
	if !ok {
		return errors.New("invalid data type for mutation text codec: expected SingleMutation")
	}

	cmdio.Success(w, "dashboard %q %s", result.Target.Name, result.Action)
	return nil
}

// newDashboardMutation builds the shared SingleMutation result for a
// dashboard mutation. obj may be nil (delete has no returned object).
//
// Changed is set only where the command can actually tell: a successful
// create or delete is always a real state change, while an update PUT may
// have written an identical manifest — the server does not report no-ops, so
// update leaves Changed nil (omitted).
func newDashboardMutation(action string, desc resources.Descriptor, name string, obj *unstructured.Unstructured) cmdio.SingleMutation {
	target := cmdio.MutationTarget{Kind: desc.Kind, Name: name}
	if obj != nil {
		target.UID = string(obj.GetUID())
		target.Namespace = obj.GetNamespace()
	}

	result := cmdio.NewSingleMutation(action, target)
	if action == "created" || action == "deleted" {
		changed := true
		result.Changed = &changed
	}
	return result
}

// ---------------------------------------------------------------------------
// list command
// ---------------------------------------------------------------------------

const defaultDashboardListLimit int64 = 50

type listOpts struct {
	IO            cmdio.Options
	APIVersion    string
	Limit         int64
	ContinueToken string
	IncludeDrafts bool
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", dashboardListTable("").Codec(cmdio.FormatTable))
	o.IO.RegisterCustomCodec("wide", dashboardListTable("").Codec(cmdio.FormatWide))
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.StringVar(&o.APIVersion, "api-version", "", "API version to use (e.g. dashboard.grafana.app/v1); defaults to server preferred version")
	flags.Int64Var(&o.Limit, "limit", defaultDashboardListLimit, "Maximum number of dashboards to return in one page (0 fetches all pages)")
	flags.StringVar(&o.ContinueToken, "continue", "", "Continue token for the next page (requires --limit > 0; use the token shown by a previous limited response)")
	flags.BoolVar(&o.IncludeDrafts, "include-drafts", false, "Include draft dashboards, which are hidden by default when the org's draft mode is on")
}

// listOptions builds the list request. --include-drafts adds Grafana's
// include-drafts selector only when draft mode is on: when it is off nothing
// is hidden, and a Grafana that predates draft mode would read the selector
// as a real label filter and match no dashboards. The bool reports that
// --include-drafts was set but the selector was left out.
func (o *listOpts) listOptions(draftMode func() bool) (metav1.ListOptions, bool) {
	listOpts := metav1.ListOptions{Limit: o.Limit, Continue: o.ContinueToken}
	if !o.IncludeDrafts {
		return listOpts, false
	}
	if !draftMode() {
		return listOpts, true
	}
	listOpts.LabelSelector = grafanameta.LabelKeyIncludeDrafts + "=true"
	return listOpts, false
}

func (o *listOpts) Validate() error {
	if o.Limit < 0 {
		return fmt.Errorf("--limit must be >= 0, got %d", o.Limit)
	}
	if o.ContinueToken != "" && o.Limit == 0 {
		return errors.New("--continue requires --limit > 0")
	}
	return o.IO.Validate()
}

// newListCommand returns the `dashboards list` subcommand.
func newListCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &listOpts{}

	cmd := &cobra.Command{
		Use:     "list",
		Short:   "List dashboards",
		Aliases: []string{"ls"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			ctx := cmd.Context()
			cfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}

			desc, err := descriptor.Resolve(ctx, cfg, opts.APIVersion)
			if err != nil {
				return err
			}

			client, err := dynamic.NewDefaultNamespacedClient(cfg)
			if err != nil {
				return err
			}

			listOptions, draftsDropped := opts.listOptions(func() bool {
				return coredashboards.DraftModeEnabled(ctx, client)
			})
			if draftsDropped {
				cmdio.EmitWarn(cmd.ErrOrStderr(),
					"--include-drafts has no effect: the org's draft mode is off or its setting could not be read, so any drafts stay hidden")
			}

			list, err := client.List(ctx, desc, listOptions)
			if err != nil {
				return err
			}

			// Wide output needs the Grafana URL for link synthesis. Re-register
			// with runtime context after cfg is loaded.
			if opts.IO.OutputFormat == "wide" {
				opts.IO.RegisterCustomCodec("wide", dashboardListTable(cfg.GrafanaURL).Codec(cmdio.FormatWide))
			}

			if err := opts.IO.Encode(cmd.OutOrStdout(), list); err != nil {
				return err
			}

			emitListPaginationHint(cmd.ErrOrStderr(), os.Args, list, opts)
			return nil
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

func emitListPaginationHint(w io.Writer, argv []string, list *unstructured.UnstructuredList, opts *listOpts) {
	if list.GetContinue() == "" || !shouldEmitListPaginationHint(opts.IO.OutputFormat) {
		return
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = int64(len(list.Items))
	}

	cmdio.EmitHint(
		w,
		fmt.Sprintf("showing %d dashboards; more pages are available", len(list.Items)),
		cmdio.BuildPaginationCommand(argv, limit, list.GetContinue()),
	)
}

func shouldEmitListPaginationHint(outputFormat string) bool {
	return outputFormat == "table" || outputFormat == "wide"
}

// ---------------------------------------------------------------------------
// get command
// ---------------------------------------------------------------------------

type getOpts struct {
	IO         cmdio.Options
	APIVersion string
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("table", dashboardGetTable("").Codec(cmdio.FormatTable))
	o.IO.RegisterCustomCodec("wide", dashboardGetTable("").Codec(cmdio.FormatWide))
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.StringVar(&o.APIVersion, "api-version", "", "API version to use (e.g. dashboard.grafana.app/v1); defaults to server preferred version")
}

func (o *getOpts) Validate() error {
	return o.IO.Validate()
}

// newGetCommand returns the `dashboards get <name>` subcommand.
func newGetCommand(loader GrafanaConfigLoader) *cobra.Command {
	opts := &getOpts{}

	cmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Get a dashboard by name",
		Long:  "Get a Grafana dashboard by its Kubernetes resource name.\n\nThe `name` argument equals the legacy Dashboard UID.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			ctx := cmd.Context()
			cfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}

			desc, err := descriptor.Resolve(ctx, cfg, opts.APIVersion)
			if err != nil {
				return err
			}

			client, err := dynamic.NewDefaultNamespacedClient(cfg)
			if err != nil {
				return err
			}

			item, err := client.Get(ctx, desc, args[0], metav1.GetOptions{})
			if err != nil {
				return err
			}

			// Wide codec needs the Grafana URL for link synthesis.
			// Re-register with the real URL after cfg is loaded.
			if opts.IO.OutputFormat == "wide" {
				opts.IO.RegisterCustomCodec("wide", dashboardGetTable(cfg.GrafanaURL).Codec(cmdio.FormatWide))
			}

			return opts.IO.Encode(cmd.OutOrStdout(), item)
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

// ---------------------------------------------------------------------------
// create command
// ---------------------------------------------------------------------------

type createOpts struct {
	IO         cmdio.Options
	APIVersion string
	Filename   string
	Draft      bool
}

func (o *createOpts) setup(flags *pflag.FlagSet) {
	// The create result is a SingleMutation document through the codec
	// system: the default text codec prints the familiar one-line receipt;
	// agent mode and explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &singleMutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)

	flags.StringVarP(&o.Filename, "filename", "f", "", "Path to JSON/YAML manifest file ('-' reads from stdin)")
	flags.StringVar(&o.APIVersion, "api-version", "", "API version to use (e.g. dashboard.grafana.app/v1); defaults to server preferred version")
	flags.BoolVar(&o.Draft, "draft", false, "Create the dashboard as a draft (adds the grafana.app/lifecycle=draft label)")
}

func (o *createOpts) Validate() error {
	if o.Filename == "" {
		return errors.New("--filename / -f is required")
	}
	return o.IO.Validate()
}

// newCreateCommand returns the `dashboards create` subcommand.
// It reads a JSON or YAML manifest from a file (-f) or stdin.
func newCreateCommand(loader GrafanaConfigLoader) *cobra.Command {
	return newCreateCommandWithDeps(&mutationDeps{loader: loader})
}

func newCreateCommandWithDeps(deps *mutationDeps) *cobra.Command {
	opts := &createOpts{}

	cmd := &cobra.Command{
		Use:   "create -f <file>",
		Short: "Create a dashboard from a manifest",
		Long: `Create a dashboard from a manifest.

Pass --draft to create the dashboard as a draft: it gets the
grafana.app/lifecycle=draft label, and Grafanas that support drafts keep it
out of dashboard lists until it is published. If the org's draft mode is off
or unavailable, the label is still set and a warning on stderr says the
dashboard is not hidden. Without --draft the manifest is sent as is, whatever
the org's draft mode setting.

To publish a draft later, fetch it with 'gcx dashboards get <name> -o yaml',
delete the grafana.app/lifecycle label, and apply it with
'gcx dashboards update <name> -f <file>'.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			ctx := cmd.Context()
			client, desc, err := deps.resolve(ctx, opts.APIVersion)
			if err != nil {
				return err
			}

			obj, err := readManifest(opts.Filename)
			if err != nil {
				return err
			}

			if opts.Draft {
				if err := grafanameta.MarkDraft(obj); err != nil {
					source := opts.Filename
					if source == "-" {
						source = "stdin"
					}
					return gcxerrors.NewCommandUsageError(cmd, "", fmt.Errorf("--draft cannot apply to %s: %w", source, err))
				}
			}

			grafanameta.GrantCreatorPermissions(obj)

			created, err := client.Create(ctx, desc, obj, metav1.CreateOptions{})
			if err != nil {
				return err
			}

			result := newDashboardMutation("created", desc, created.GetName(), created)
			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}

			// The setting only picks the message: what create sends never
			// depends on it.
			if grafanameta.IsDraft(created) {
				if deps.draftModeEnabled(ctx, client) {
					cmdio.EmitHint(cmd.ErrOrStderr(),
						fmt.Sprintf("dashboard %q was created as a draft; dashboard lists leave drafts out by default", created.GetName()),
						"gcx dashboards list --include-drafts")
				} else {
					cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf(
						"dashboard %q has the %s=%s label, but draft mode is off or unavailable on this stack, so it is not hidden from dashboard lists",
						created.GetName(), grafanameta.LabelKeyLifecycle, grafanameta.LifecycleDraft))
				}
			}
			return nil
		},
	}

	opts.setup(cmd.Flags())
	_ = cmd.MarkFlagRequired("filename")

	return cmd
}

// ---------------------------------------------------------------------------
// update command
// ---------------------------------------------------------------------------

type updateOpts struct {
	IO         cmdio.Options
	APIVersion string
	Filename   string
}

func (o *updateOpts) setup(flags *pflag.FlagSet) {
	// The update result is a SingleMutation document through the codec
	// system: the default text codec prints the familiar one-line receipt;
	// agent mode and explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &singleMutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)

	flags.StringVarP(&o.Filename, "filename", "f", "", "Path to JSON/YAML manifest file ('-' reads from stdin)")
	flags.StringVar(&o.APIVersion, "api-version", "", "API version to use (e.g. dashboard.grafana.app/v1); defaults to server preferred version")
}

func (o *updateOpts) Validate() error {
	if o.Filename == "" {
		return errors.New("--filename / -f is required")
	}
	return o.IO.Validate()
}

// newUpdateCommand returns the `dashboards update <name>` subcommand.
func newUpdateCommand(loader GrafanaConfigLoader) *cobra.Command {
	return newUpdateCommandWithDeps(&mutationDeps{loader: loader})
}

func newUpdateCommandWithDeps(deps *mutationDeps) *cobra.Command {
	opts := &updateOpts{}

	cmd := &cobra.Command{
		Use:   "update <name> -f <file>",
		Short: "Update a dashboard from a manifest",
		Long: `Update a Grafana dashboard from a JSON or YAML manifest.

The manifest must include metadata.resourceVersion captured by a recent
'gcx dashboards get'. The server uses it for optimistic concurrency: if
the dashboard has been modified by another writer since the manifest was
fetched, the update fails with a conflict error and the hint to re-fetch.

Recommended workflow:

  gcx dashboards get <name> -o yaml > dashboard.yaml
  # edit dashboard.yaml
  gcx dashboards update <name> -f dashboard.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			ctx := cmd.Context()
			client, desc, err := deps.resolve(ctx, opts.APIVersion)
			if err != nil {
				return err
			}

			obj, err := readManifest(opts.Filename)
			if err != nil {
				return err
			}

			// Ensure the name in the manifest matches the CLI argument.
			obj.SetName(args[0])

			updated, err := client.Update(ctx, desc, obj, metav1.UpdateOptions{})
			if err != nil {
				return wrapUpdateError(args[0], err)
			}

			result := newDashboardMutation("updated", desc, updated.GetName(), updated)
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}

	opts.setup(cmd.Flags())
	_ = cmd.MarkFlagRequired("filename")

	return cmd
}

// ---------------------------------------------------------------------------
// delete command
// ---------------------------------------------------------------------------

type deleteOpts struct {
	IO         cmdio.Options
	APIVersion string
	Force      bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet) {
	// The delete result is a SingleMutation document through the codec
	// system: the default text codec prints the familiar one-line receipt;
	// agent mode and explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &singleMutationTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)

	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
	flags.StringVar(&o.APIVersion, "api-version", "", "API version to use (e.g. dashboard.grafana.app/v1); defaults to server preferred version")
}

func (o *deleteOpts) Validate() error {
	return o.IO.Validate()
}

// newDeleteCommand returns the `dashboards delete <name>` subcommand.
// It prompts for confirmation unless --force is passed.
func newDeleteCommand(loader GrafanaConfigLoader) *cobra.Command {
	return newDeleteCommandWithDeps(&mutationDeps{loader: loader})
}

func newDeleteCommandWithDeps(deps *mutationDeps) *cobra.Command {
	opts := &deleteOpts{}

	cmd := &cobra.Command{
		Use:     "delete <name>",
		Short:   "Delete a dashboard",
		Aliases: []string{"rm"},
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}

			name := args[0]

			// The prompt and the "Aborted." note are interaction
			// diagnostics, not the result — stderr keeps them out of the
			// stdout document (Constitution: stdout is the result).
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete dashboard %q?", name))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			ctx := cmd.Context()
			client, desc, err := deps.resolve(ctx, opts.APIVersion)
			if err != nil {
				return err
			}

			if err := client.Delete(ctx, desc, name, metav1.DeleteOptions{}); err != nil {
				return err
			}

			result := newDashboardMutation("deleted", desc, name, nil)
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}

	opts.setup(cmd.Flags())

	return cmd
}

// wrapUpdateError augments an Update error with workflow guidance when the
// server reports an optimistic-concurrency conflict, so users see the next
// step (re-fetch) rather than a bare K8s status message.
func wrapUpdateError(name string, err error) error {
	if err == nil {
		return nil
	}
	if !apierrors.IsConflict(err) {
		return err
	}
	return fmt.Errorf(
		"%w\n\nthe dashboard was modified after you fetched it; re-run "+
			"'gcx dashboards get %s -o yaml' to capture the latest "+
			"metadata.resourceVersion, re-apply your edits, and update again",
		err, name,
	)
}

// readManifest reads an unstructured K8s object from the given file path
// or from stdin when filename is "-".
func readManifest(filename string) (*unstructured.Unstructured, error) {
	if filename == "" {
		return nil, errors.New("--filename / -f is required")
	}

	var reader io.Reader
	if filename == "-" {
		reader = io.LimitReader(os.Stdin, 32<<20)
	} else {
		f, err := os.Open(filename)
		if err != nil {
			return nil, fmt.Errorf("failed to open %q: %w", filename, err)
		}
		defer f.Close()
		reader = f
	}

	return decodeManifest(reader)
}

// decodeManifest decodes a JSON or YAML manifest into an unstructured object.
// It tries JSON first, then falls back to YAML via the format package codec.
func decodeManifest(r io.Reader) (*unstructured.Unstructured, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, fmt.Errorf("failed to read manifest: %w", err)
	}

	// Detect format upfront: JSON objects/arrays start with '{' or '['.
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		// Treat as JSON and surface the parse error directly.
		obj := &unstructured.Unstructured{}
		if err := obj.UnmarshalJSON(data); err != nil {
			return nil, fmt.Errorf("failed to parse JSON manifest: %w", err)
		}
		return obj, nil
	}

	// Fall back to YAML: decode into map[string]any, then re-encode as JSON.
	var rawObj map[string]any
	yamlCodec := format.NewYAMLCodec()
	if yamlErr := yamlCodec.Decode(bytes.NewReader(data), &rawObj); yamlErr != nil {
		return nil, fmt.Errorf("manifest is neither valid JSON nor YAML: %w", yamlErr)
	}

	obj2 := &unstructured.Unstructured{Object: rawObj}
	return obj2, nil
}
