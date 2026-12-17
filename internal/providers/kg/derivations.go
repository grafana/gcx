package kg

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/process"
	"github.com/grafana/gcx/internal/resources/remote"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// derivationDeps holds what the derivations commands call. Production code
// binds the kgatlas.ext.grafana.app kinds through discovery; tests inject
// fixed bindings and a pusher over a fake client.
type derivationDeps struct {
	derivations   native.Binding
	tenantSchemas native.Binding
	sharedSchemas native.Binding
	newPusher     func(ctx context.Context, cfg config.NamespacedRESTConfig, guard remote.GuardConfig) (*remote.Pusher, error)
	// assumeServerDryRun returns the current context's
	// resources.assume-server-dry-run list, the same one 'gcx resources push'
	// gives the dry-run guard.
	assumeServerDryRun func(ctx context.Context) []string
}

// contextConfigLoader is the part of providers.ConfigLoader that reads the
// current context.
type contextConfigLoader interface {
	LoadConfig(ctx context.Context) (config.Config, error)
}

func newDerivationsCommand(loader RESTConfigLoader) *cobra.Command {
	bind := func(resource string) native.Binding {
		return native.Bind(loader, native.Config{Group: derivationsGroup, Resource: resource})
	}
	return newDerivationsCommandWithDeps(derivationDeps{
		derivations:   bind(derivationsResource),
		tenantSchemas: bind(tenantSchemasResource),
		sharedSchemas: bind(sharedSchemasResource),
		newPusher:     remote.NewDefaultPusher,
		assumeServerDryRun: func(ctx context.Context) []string {
			l, ok := loader.(contextConfigLoader)
			if !ok {
				return nil
			}
			// A config that cannot be read leaves the guard's built-in
			// allowlist, which is the safe default.
			cfg, err := l.LoadConfig(ctx)
			if err != nil || cfg.GetCurrentContext() == nil {
				return nil
			}
			return cfg.GetCurrentContext().AssumeServerDryRun()
		},
	})
}

func newDerivationsCommandWithDeps(deps derivationDeps) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "derivations",
		Short: "Manage the stack's relationship derivations (KgRelationDerivation).",
		Long: `A relationship derivation (KgRelationDerivation) tells the Knowledge Graph
to link two entity types by matching their properties, for example your own
entity type to the telemetry metrics.Service. The Knowledge Graph re-applies
derivations every model build, so entities created later are linked too.

push checks a derivation against the schemas the stack has loaded before it
publishes it, because the Knowledge Graph accepts a derivation that cannot
link anything and reports no error. The resource has no status, so these
commands cannot show the links a derivation created.

The same resources are kgrelationderivations.kgatlas.ext.grafana.app in
'gcx resources'.`,
	}
	cmd.AddCommand(
		newDerivationsListCommand(deps),
		newDerivationsGetCommand(deps),
		newDerivationsPushCommand(deps),
		newDerivationsDeleteCommand(deps),
	)
	// The kgatlas API is v1alpha1, so the commands may still change.
	agent.MarkExperimental(cmd)
	return cmd
}

// ---------------------------------------------------------------------------
// list / get
// ---------------------------------------------------------------------------

type derivationsReadOpts struct {
	IO cmdio.Options
}

func (o *derivationsReadOpts) setup(flags *pflag.FlagSet, list bool) {
	if list {
		table := cmdio.TableAdapter[*unstructured.UnstructuredList, unstructured.Unstructured]{
			Table: DerivationTable(),
			Rows: func(items *unstructured.UnstructuredList) ([]unstructured.Unstructured, error) {
				return items.Items, nil
			},
		}
		o.IO.RegisterCustomCodec(cmdio.FormatTable, table.Codec(cmdio.FormatTable))
		o.IO.RegisterCustomCodec(cmdio.FormatWide, table.Codec(cmdio.FormatWide))
		o.IO.DefaultFormat(cmdio.FormatTable)
	} else {
		table := cmdio.TableAdapter[*unstructured.Unstructured, unstructured.Unstructured]{
			Table: DerivationTable(),
			Rows: func(item *unstructured.Unstructured) ([]unstructured.Unstructured, error) {
				return []unstructured.Unstructured{*item}, nil
			},
		}
		o.IO.RegisterCustomCodec(cmdio.FormatTable, table.Codec(cmdio.FormatTable))
		o.IO.RegisterCustomCodec(cmdio.FormatWide, table.Codec(cmdio.FormatWide))
		o.IO.DefaultFormat("yaml")
	}
	o.IO.BindFlags(flags)
}

func newDerivationsListCommand(deps derivationDeps) *cobra.Command {
	opts := &derivationsReadOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the stack's relationship derivations.",
		Long: `List the stack's KgRelationDerivation resources with the entity types each
one links and the properties it matches. Derivations shared across stacks
(SystemKgRelationDerivation) are not listed.`,
		Args: cobra.NoArgs,
		Example: `  # List derivations
  gcx kg derivations list

  # Show the imports as well
  gcx kg derivations list -o wide

  # Return the manifests as JSON
  gcx kg derivations list -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			access, err := deps.derivations.Load(cmd.Context(), native.LoadOptions{})
			if err != nil {
				return err
			}
			list, err := access.Client.List(cmd.Context(), access.Descriptor, metav1.ListOptions{})
			if err != nil {
				return err
			}
			if list.Items == nil {
				list.Items = []unstructured.Unstructured{}
			}
			return opts.IO.Encode(cmd.OutOrStdout(), list)
		},
	}
	opts.setup(cmd.Flags(), true)
	return cmd
}

func newDerivationsGetCommand(deps derivationDeps) *cobra.Command {
	opts := &derivationsReadOpts{}
	cmd := &cobra.Command{
		Use:   "get <name>",
		Short: "Get a relationship derivation manifest by name.",
		Long: `Get one KgRelationDerivation manifest by its metadata.name. The YAML output
can be edited and published again with 'gcx kg derivations push'.`,
		Args: cobra.ExactArgs(1),
		Example: `  # Show a derivation
  gcx kg derivations get checkout-component-service

  # Save it for editing
  gcx kg derivations get checkout-component-service -o yaml > derivation.yaml`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			access, err := deps.derivations.Load(cmd.Context(), native.LoadOptions{})
			if err != nil {
				return err
			}
			obj, err := access.Client.Get(cmd.Context(), access.Descriptor, args[0], metav1.GetOptions{})
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), obj)
		},
	}
	opts.setup(cmd.Flags(), false)
	return cmd
}

// DerivationTable renders KgRelationDerivation objects.
func DerivationTable() cmdio.Table[unstructured.Unstructured] {
	spec := func(item unstructured.Unstructured, field string) string {
		v, _, _ := unstructured.NestedString(item.Object, "spec", field)
		return v
	}
	return cmdio.Table[unstructured.Unstructured]{Columns: []cmdio.Column[unstructured.Unstructured]{
		{Header: "NAME", Content: func(item unstructured.Unstructured) string { return item.GetName() }},
		{Header: "FROM", Content: func(item unstructured.Unstructured) string { return spec(item, "from") }},
		{Header: "RELATIONSHIP", Content: func(item unstructured.Unstructured) string { return spec(item, "relationshipType") }},
		{Header: "TO", Content: func(item unstructured.Unstructured) string { return spec(item, "to") }},
		{Header: "MATCH", Content: func(item unstructured.Unstructured) string {
			pairs, _, _ := unstructured.NestedSlice(item.Object, "spec", "match")
			out := make([]string, 0, len(pairs))
			for _, raw := range pairs {
				pair, _ := raw.(map[string]any)
				from, _ := pair["fromProperty"].(string)
				to, _ := pair["toProperty"].(string)
				entry := from + "=" + to
				// matchIfBothMissing (kg-atlas ADR-0031) shows only when the
				// pair sets it, so pairs without it keep the from=to form.
				if flag, ok := pair["matchIfBothMissing"].(bool); ok {
					entry += fmt.Sprintf("(bothMissing:%t)", flag)
				}
				out = append(out, entry)
			}
			return strings.Join(out, ",")
		}},
		{Header: "IMPORTS", Visible: cmdio.WideOnly, Content: func(item unstructured.Unstructured) string {
			imports, _, _ := unstructured.NestedSlice(item.Object, "spec", "imports")
			out := make([]string, 0, len(imports))
			for _, raw := range imports {
				imp, _ := raw.(map[string]any)
				domain, _ := imp["domain"].(string)
				version, _ := imp["version"].(string)
				entry := domain + "/" + version
				if alias, _ := imp["alias"].(string); alias != "" {
					entry += " as " + alias
				}
				out = append(out, entry)
			}
			return strings.Join(out, ",")
		}},
	}}
}

// ---------------------------------------------------------------------------
// push
// ---------------------------------------------------------------------------

type derivationsPushOpts struct {
	IO             cmdio.Options
	File           string
	DryRun         bool
	SkipValidation bool
	IncludeManaged bool
}

func (o *derivationsPushOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &derivationPushTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "file", "f", "", "Path to one KgRelationDerivation manifest in YAML or JSON ('-' reads stdin)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Run the checks and a dry-run push; change nothing")
	flags.BoolVar(&o.SkipValidation, "skip-validation", false, "Publish without checking the derivation against the stack's loaded schemas")
	flags.BoolVar(&o.IncludeManaged, "include-managed", false, "Push even if the manifest is marked as managed by another tool")
}

func (o *derivationsPushOpts) Validate(cmd *cobra.Command) error {
	if strings.TrimSpace(o.File) == "" {
		return gcxerrors.NewCommandUsageError(cmd, "--file / -f is required and must not be empty", nil)
	}
	return o.IO.Validate()
}

// DerivationPushResult is the result of 'gcx kg derivations push'.
type DerivationPushResult struct {
	cmdio.SingleMutation `json:",inline" yaml:",inline"`

	// SkipReason says why nothing was sent, when Action is "skipped" or
	// "checked".
	SkipReason string `json:"skip_reason,omitempty" yaml:"skip_reason,omitempty"`
	// Validated is false when --skip-validation was set.
	Validated bool `json:"validated" yaml:"validated"`
	// Warnings are the checks that found a likely problem without blocking
	// the push. They are also written to stderr.
	Warnings []DerivationProblem `json:"warnings" yaml:"warnings"`
}

func newDerivationsPushCommand(deps derivationDeps) *cobra.Command {
	opts := &derivationsPushOpts{}
	cmd := &cobra.Command{
		Use:   "push -f <file>",
		Short: "Check a relationship derivation and publish it to the stack.",
		Long: `Create or update one KgRelationDerivation from a manifest. The namespace comes
from the current context, so the manifest can omit it.

Before publishing, push reads the schemas the stack has loaded (SystemKgSchema
and the stack's own KgSchema) and checks that every import is loaded at its
version and ready, that every reference prefix names an import, and that
from and to are declared by their schema. Any of these errors stops the push.
It warns when a match property or the relationship type is not declared, or
when the derivation falls outside the first 20 by name, which are the ones
the Knowledge Graph applies. --skip-validation publishes without the checks;
the manifest must still be a KgRelationDerivation.

--dry-run runs the checks and sends nothing; the result action is "checked",
meaning only gcx checked it. Listing
kgrelationderivations.kgatlas.ext.grafana.app in the context's
resources.assume-server-dry-run sends the dry run to the server instead. gcx
does not verify that kgatlas honors server-side dry run: add it only if you
know it does, because an API that ignores dry run writes the derivation.`,
		Args: cobra.NoArgs,
		Example: `  # Check and publish a derivation
  gcx kg derivations push -f derivation.yaml

  # Check a derivation and change nothing
  gcx kg derivations push -f derivation.yaml --dry-run

  # Publish from stdin and return a JSON result
  cat derivation.yaml | gcx kg derivations push -f - -o json`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			return runDerivationsPush(cmd, deps, opts)
		},
	}
	opts.setup(cmd.Flags())
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func runDerivationsPush(cmd *cobra.Command, deps derivationDeps, opts *derivationsPushOpts) error {
	ctx := cmd.Context()
	obj, err := native.ReadManifest(opts.File, cmd.InOrStdin())
	if err != nil {
		return err
	}

	// The kind and group are always checked: --skip-validation must not let
	// this command push another kind through the shared pusher.
	if envelope := checkDerivationEnvelope(obj); hasErrors(envelope) {
		return derivationValidationError(obj.GetName(), envelope)
	}
	// The manifest's own problems need no API call.
	local := validateDerivationManifest(obj, nil)
	if !opts.SkipValidation && hasErrors(local) {
		return derivationValidationError(obj.GetName(), local)
	}

	apiVersion := obj.GetAPIVersion()
	if _, err := native.ParseAPIVersion(derivationsGroup, apiVersion); err != nil {
		return gcxerrors.NewCommandUsageError(cmd, err.Error(), nil)
	}
	access, err := deps.derivations.Load(ctx, native.LoadOptions{APIVersion: apiVersion})
	if err != nil {
		return err
	}

	var warnings []DerivationProblem
	if !opts.SkipValidation {
		problems, err := checkDerivationAgainstStack(ctx, deps, access, obj)
		if err != nil {
			return schemaReadError(err)
		}
		if hasErrors(problems) {
			return derivationValidationError(obj.GetName(), problems)
		}
		warnings = problems
	}
	for _, w := range warnings {
		cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("derivation %s: %s", obj.GetName(), w))
	}

	guard := remote.GuardConfig{Warn: cmd.ErrOrStderr()}
	if deps.assumeServerDryRun != nil {
		guard.AssumeServerDryRun = deps.assumeServerDryRun(ctx)
	}
	pusher, err := deps.newPusher(ctx, access.Config, guard)
	if err != nil {
		return err
	}
	src := resources.SourceInfo{Path: opts.File, Format: format.YAML}
	if opts.File == "-" {
		src.Path = ""
	}
	summary, err := pusher.Push(ctx, remote.PushRequest{
		Resources:        resources.NewResources(resources.MustFromObject(obj.Object, src)),
		Processors:       []remote.Processor{process.NewNamespaceOverrider(access.Config.Namespace), &process.ManagerFieldsAppender{}},
		MaxConcurrency:   1,
		StopOnError:      true,
		DryRun:           opts.DryRun,
		NoPushFailureLog: true,
		IncludeManaged:   opts.IncludeManaged,
		IncludeSuccesses: true,
	})
	if err != nil {
		return fmt.Errorf("push derivation %q: %w", obj.GetName(), err)
	}
	if failures := summary.Failures(); len(failures) > 0 {
		return fmt.Errorf("push derivation %q: %w", obj.GetName(), failures[0].Error)
	}

	target := cmdio.MutationTarget{Kind: derivationKind, Name: obj.GetName(), Namespace: access.Config.Namespace}
	result := DerivationPushResult{Validated: !opts.SkipValidation, Warnings: warnings}
	if result.Warnings == nil {
		result.Warnings = []DerivationProblem{}
	}
	switch successes := summary.Successes(); {
	case len(successes) > 0:
		target.UID = successes[0].UID
		// Changed stays nil: the pusher can't tell an update from a no-op.
		result.SingleMutation = cmdio.NewSingleMutation(successes[0].Action, target)
	case summary.SuccessCount() > 0:
		result.SingleMutation = cmdio.NewSingleMutation("pushed", target)
	case opts.DryRun && summary.SkippedReasons()[notServerVerified] > 0:
		// The dry-run guard sent nothing because kgatlas is not known to
		// honor server-side dry run: gcx's checks are the only ones that ran.
		result.SingleMutation = cmdio.NewSingleMutation(actionChecked, target)
		result.SkipReason = notServerVerified
	default:
		result.SingleMutation = cmdio.NewSingleMutation("skipped", target)
		result.SkipReason = "the manifest is marked as managed by another tool; pass --include-managed to push it"
		for reason := range summary.SkippedReasons() {
			result.SkipReason = reason
		}
	}
	result.DryRun = opts.DryRun
	return opts.IO.Encode(cmd.OutOrStdout(), result)
}

const (
	// notServerVerified is the skip reason the shared pusher records when the
	// dry-run guard sends nothing.
	notServerVerified = "not server-verified"
	// actionChecked is the push action of a dry run that only gcx checked.
	actionChecked = "checked"
)

// schemaReadError leaves an auth failure to the shared converter, which gives
// it exit code 3 and the re-authentication advice: wrapping it in a
// DetailedError would stop the converter from classifying it.
func schemaReadError(err error) error {
	if apierrors.IsUnauthorized(err) || apierrors.IsForbidden(err) ||
		errors.Is(err, auth.ErrRefreshTokenExpired) || errors.Is(err, auth.ErrRefreshTokenMissing) {
		return fmt.Errorf("read the stack's Knowledge Graph schemas to check the derivation: %w", err)
	}
	return &gcxerrors.DetailedError{
		Summary: "could not read the stack's Knowledge Graph schemas to check the derivation",
		Parent:  err,
		Suggestions: []string{
			"Check that the current context can read systemkgschemas and kgschemas in kgatlas.ext.grafana.app",
			"Pass --skip-validation to publish without the checks",
		},
	}
}

// checkDerivationAgainstStack runs every check, reading the stack's schemas
// and its other derivations.
func checkDerivationAgainstStack(ctx context.Context, deps derivationDeps, access native.Access, obj *unstructured.Unstructured) ([]DerivationProblem, error) {
	list := func(b native.Binding) ([]unstructured.Unstructured, error) {
		a, err := b.Load(ctx, native.LoadOptions{})
		if err != nil {
			return nil, err
		}
		l, err := a.Client.List(ctx, a.Descriptor, metav1.ListOptions{})
		if err != nil {
			return nil, err
		}
		return l.Items, nil
	}
	shared, err := list(deps.sharedSchemas)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", sharedSchemasResource, err)
	}
	tenant, err := list(deps.tenantSchemas)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", tenantSchemasResource, err)
	}
	existing, err := access.Client.List(ctx, access.Descriptor, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", derivationsResource, err)
	}
	names := make([]string, 0, len(existing.Items))
	for _, item := range existing.Items {
		names = append(names, item.GetName())
	}
	problems := validateDerivationManifest(obj, newDerivationSchemas(shared, tenant))
	return append(problems, checkDerivationCount(obj.GetName(), names)...), nil
}

func derivationValidationError(name string, problems []DerivationProblem) error {
	var errs, warns []string
	for _, p := range problems {
		if p.Severity == severityError {
			errs = append(errs, "- "+p.String())
		} else {
			warns = append(warns, "- "+p.String())
		}
	}
	details := strings.Join(errs, "\n")
	if len(warns) > 0 {
		details += "\nWarnings:\n" + strings.Join(warns, "\n")
	}
	label := "derivation"
	if name != "" {
		label = fmt.Sprintf("derivation %q", name)
	}
	return &gcxerrors.DetailedError{
		Summary: fmt.Sprintf("%s failed %d check(s); nothing was pushed", label, len(errs)),
		Details: details,
		Suggestions: []string{
			"Fix the references above; 'gcx resources get systemkgschemas.kgatlas.ext.grafana.app kgschemas.kgatlas.ext.grafana.app' shows the loaded schemas",
			"Pass --skip-validation to publish anyway",
		},
	}
}

type derivationPushTextCodec struct{}

func (*derivationPushTextCodec) Format() format.Format { return "text" }
func (*derivationPushTextCodec) Decode(io.Reader, any) error {
	return errors.New("text format does not support decoding")
}
func (*derivationPushTextCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(DerivationPushResult)
	if !ok {
		return fmt.Errorf("derivation push: unsupported type %T", v)
	}
	switch {
	case r.Action == actionChecked && r.Validated:
		cmdio.Success(w, "Derivation %q passed gcx's checks (dry run, nothing sent; the server did not check it)", r.Target.Name)
	case r.Action == actionChecked:
		cmdio.Info(w, "Derivation %q is a KgRelationDerivation; its references were not checked (--skip-validation) and nothing was sent (dry run)", r.Target.Name)
	case r.Action == "skipped":
		cmdio.Info(w, "Derivation %q not pushed: %s", r.Target.Name, r.SkipReason)
	case r.DryRun:
		cmdio.Success(w, "Derivation %q passed the checks (dry run, nothing changed)", r.Target.Name)
	default:
		cmdio.Success(w, "Derivation %q %s", r.Target.Name, r.Action)
	}
	return nil
}

// ---------------------------------------------------------------------------
// delete
// ---------------------------------------------------------------------------

type derivationsDeleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *derivationsDeleteOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &derivationDeleteTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.BoolVar(&o.Force, "force", false, "Skip the confirmation prompt")
}

func newDerivationsDeleteCommand(deps derivationDeps) *cobra.Command {
	opts := &derivationsDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a relationship derivation by name after confirmation.",
		Long: `Delete one KgRelationDerivation. The Knowledge Graph stops re-asserting its
links, and they expire a few minutes later. Without --force, delete asks for
confirmation; in agent mode, pass --force.`,
		Args: cobra.ExactArgs(1),
		Example: `  # Delete a derivation after confirmation
  gcx kg derivations delete checkout-component-service

  # Delete without a prompt
  gcx kg derivations delete checkout-component-service --force`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			name := args[0]
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force, fmt.Sprintf("Delete relationship derivation %q?", name))
			if err != nil {
				return err
			}
			if !proceed {
				return &gcxerrors.DetailedError{
					Summary:  gcxerrors.SummaryOperationCancelled,
					Details:  fmt.Sprintf("confirmation was declined; derivation %q was not changed", name),
					ExitCode: new(gcxerrors.ExitCancelled),
				}
			}
			access, err := deps.derivations.Load(cmd.Context(), native.LoadOptions{})
			if err != nil {
				return err
			}
			if err := access.Client.Delete(cmd.Context(), access.Descriptor, name, metav1.DeleteOptions{}); err != nil {
				return err
			}
			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{Kind: derivationKind, Name: name, Namespace: access.Config.Namespace})
			changed := true
			result.Changed = &changed
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type derivationDeleteTextCodec struct{}

func (*derivationDeleteTextCodec) Format() format.Format { return "text" }
func (*derivationDeleteTextCodec) Decode(io.Reader, any) error {
	return errors.New("text format does not support decoding")
}
func (*derivationDeleteTextCodec) Encode(w io.Writer, v any) error {
	m, ok := v.(cmdio.SingleMutation)
	if !ok {
		return fmt.Errorf("derivation delete: unsupported type %T", v)
	}
	cmdio.Success(w, "Derivation %q deleted", m.Target.Name)
	return nil
}
