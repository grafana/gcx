package faro

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/pinot"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// journeyQueryConfigLoader is the subset of *providers.ConfigLoader used by
// query-journey for context loading, Grafana REST config, and datasource caching.
type journeyQueryConfigLoader interface {
	dsquery.ConfigLoader
	dsquery.DatasourceSaver
}

// newJourneyPinotRunner constructs the Pinot query runner; tests swap this
// seam to verify query-journey without hitting a live server.
var newJourneyPinotRunner = func(cfg config.NamespacedRESTConfig) (pinotQuerier, error) { //nolint:gochecknoglobals // package test seam
	return pinot.NewClient(cfg)
}

// journeyNow returns the current UTC clock; tests swap this seam for deterministic ranges.
var journeyNow = func() time.Time { return time.Now().UTC() } //nolint:gochecknoglobals // package test seam

// ---------------------------------------------------------------------------
// list-journeys command
// ---------------------------------------------------------------------------

type journeyListItem struct {
	ID                   string     `json:"id" yaml:"id"`
	Name                 string     `json:"name" yaml:"name"`
	Description          string     `json:"description,omitempty" yaml:"description,omitempty"`
	StepCount            int        `json:"step_count" yaml:"step_count"`
	DefaultWindowSeconds int        `json:"default_window_seconds" yaml:"default_window_seconds"`
	UpdatedAt            *time.Time `json:"updated_at,omitempty" yaml:"updated_at,omitempty"`
}

type journeyListResult struct {
	Type          string            `json:"type" yaml:"type"`
	SchemaVersion string            `json:"schema_version" yaml:"schema_version"`
	AppID         string            `json:"app_id" yaml:"app_id"`
	AppName       string            `json:"app_name" yaml:"app_name"`
	Items         []journeyListItem `json:"items" yaml:"items"`
	ListMeta      *cmdio.ListMeta   `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
}

// JourneyListTable declares the narrow and wide columns for list-journeys.
func JourneyListTable() cmdio.Table[journeyListItem] {
	return cmdio.Table[journeyListItem]{
		Columns: []cmdio.Column[journeyListItem]{
			{Header: "ID", Content: func(j journeyListItem) string { return j.ID }},
			{Header: "NAME", Content: func(j journeyListItem) string { return j.Name }},
			{Header: "STEPS", Content: func(j journeyListItem) string { return strconv.Itoa(j.StepCount) }},
			{Header: "WINDOW", Content: func(j journeyListItem) string { return formatWindowDuration(j.DefaultWindowSeconds) }},
			{Header: "UPDATED", Content: func(j journeyListItem) string {
				if j.UpdatedAt == nil {
					return "-"
				}
				return j.UpdatedAt.UTC().Format(time.RFC3339)
			}},
			{Header: "DESCRIPTION", Visible: cmdio.WideOnly, Content: func(j journeyListItem) string { return cmdio.OrDash(j.Description) }},
		},
		Empty: func(w io.Writer) error {
			_, err := fmt.Fprintln(w, "No journeys found.")
			return err
		},
	}
}

type journeyListEnvelopeTableCodec struct {
	name  string
	inner format.Codec
}

func (c *journeyListEnvelopeTableCodec) Format() format.Format { return format.Format(c.name) }
func (c *journeyListEnvelopeTableCodec) Decode(io.Reader, any) error {
	return fmt.Errorf("%s format does not support decoding", c.name)
}
func (c *journeyListEnvelopeTableCodec) Encode(w io.Writer, v any) error {
	res, ok := v.(journeyListResult)
	if !ok {
		return fmt.Errorf("invalid data type for %s codec: expected journeyListResult, got %T", c.name, v)
	}
	return c.inner.Encode(w, res.Items)
}

const (
	journeyAppFlagHelp  = "Frontend Observability app slug-id, numeric ID, or display name (required)"
	journeyStepFlagHelp = "Ordered step definition as key=value pairs (repeatable, 2-10 steps), e.g. type=navigation,value=/cart or type=http_request,value=/api/pay,method=POST,result=success"
	journeyDefaultName  = "Ad-hoc journey"
)

type listJourneysOpts struct {
	IO     cmdio.Options
	App    string
	Search string
	Limit  int
}

func (o *listJourneysOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.App, "app", "", journeyAppFlagHelp)
	flags.StringVar(&o.Search, "search", "", "Filter journeys by case-insensitive substring match in name or description")
	tbl := JourneyListTable()
	o.IO.RegisterCustomCodec(cmdio.FormatTable, &journeyListEnvelopeTableCodec{name: cmdio.FormatTable, inner: tbl.Codec(cmdio.FormatTable)})
	o.IO.RegisterCustomCodec(cmdio.FormatWide, &journeyListEnvelopeTableCodec{name: cmdio.FormatWide, inner: tbl.Codec(cmdio.FormatWide)})
	o.IO.DefaultFormat(cmdio.FormatTable)
	o.IO.BindFlags(flags)
	o.IO.BindListLimit(flags, &o.Limit, "journeys", journeyDefaultListLimit)
}

func (o *listJourneysOpts) Validate() error {
	o.App = strings.TrimSpace(o.App)
	if o.App == "" {
		return usageErrorf("--app is required")
	}
	return o.IO.Validate()
}

func newListJourneysCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &listJourneysOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List critical user journeys for a Frontend Observability app.",
		Long: `List saved critical user journeys for one Frontend Observability app.

Every journey belongs to a single app; there is no stack-wide list. This
command returns journey definitions only and does not run per-journey analytics
queries.

--search filters case-insensitively on journey name or description before
--limit is applied.`,
		Example: `  # List journeys for an app.
  gcx frontend journeys list --app shop-42

  # Filter journeys by name or description.
  gcx frontend journeys list --app shop-42 --search checkout

  # Output as JSON.
  gcx frontend journeys list --app shop-42 -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			client, cfg, err := loadClient(ctx, loader)
			if err != nil {
				return err
			}

			target, err := resolveApp(ctx, newAppCRUD(client, cfg.Namespace), opts.App)
			if err != nil {
				return err
			}

			journeys, err := client.ListJourneys(ctx, target.Spec.ID)
			if err != nil {
				return err
			}

			query := strings.ToLower(strings.TrimSpace(opts.Search))
			items := make([]journeyListItem, 0, len(journeys))
			for _, j := range journeys {
				desc := ""
				if j.Description != nil {
					desc = *j.Description
				}
				if query != "" && !strings.Contains(strings.ToLower(j.Name), query) && !strings.Contains(strings.ToLower(desc), query) {
					continue
				}
				items = append(items, journeyListItem{
					ID:                   j.ID,
					Name:                 j.Name,
					Description:          desc,
					StepCount:            len(j.Steps),
					DefaultWindowSeconds: j.effectiveWindowSeconds(),
					UpdatedAt:            j.UpdatedAt,
				})
			}

			page, meta := cmdio.TruncateCompleteList(items, opts.Limit)
			meta = cmdio.AttachListMeta(meta, os.Args)

			result := journeyListResult{
				Type:          journeyListResultType,
				SchemaVersion: journeyResultSchemaVersion,
				AppID:         target.Spec.ID,
				AppName:       target.Spec.Name,
				Items:         page,
				ListMeta:      meta,
			}

			if err := opts.IO.Encode(cmd.OutOrStdout(), result); err != nil {
				return err
			}
			cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), meta)
			return nil
		},
	}
	opts.setup(cmd.Flags())
	agent.MarkExperimental(cmd)
	return cmd
}

// ---------------------------------------------------------------------------
// journeys get command
// ---------------------------------------------------------------------------

type getJourneyOpts struct {
	IO  cmdio.Options
	App string
}

func (o *getJourneyOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.App, "app", "", journeyAppFlagHelp)
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func (o *getJourneyOpts) Validate() error {
	o.App = strings.TrimSpace(o.App)
	if o.App == "" {
		return usageErrorf("--app is required")
	}
	return o.IO.Validate()
}

func newGetJourneyCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &getJourneyOpts{}
	cmd := &cobra.Command{
		Use:   "get <journey-id>",
		Short: "Get a critical user journey definition for a Frontend Observability app.",
		Long: `Get one complete, editable critical user journey definition.

Defaults to YAML so the output can be redirected to a file, edited, and passed
back to "gcx frontend journeys update" or "gcx frontend journeys query -f".
Steps are returned in canonical order; file order determines start, intermediate
steps, and goal.`,
		Example: `  # Export a journey to YAML.
  gcx frontend journeys get 17 --app shop-42 -o yaml > checkout.yaml

  # Inspect as JSON.
  gcx frontend journeys get 17 --app shop-42 -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			journeyID, err := parsePositiveDecimalID(args[0], "journey-id")
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			client, cfg, err := loadClient(ctx, loader)
			if err != nil {
				return err
			}

			target, err := resolveApp(ctx, newAppCRUD(client, cfg.Namespace), opts.App)
			if err != nil {
				return err
			}

			journey, err := client.GetJourney(ctx, target.Spec.ID, journeyID)
			if err != nil {
				return err
			}

			return opts.IO.Encode(cmd.OutOrStdout(), journey)
		},
	}
	opts.setup(cmd.Flags())
	agent.MarkExperimental(cmd)
	return cmd
}

// ---------------------------------------------------------------------------
// Mutation preview result and text codec (shared by create-journey and update-journey)
// ---------------------------------------------------------------------------

type journeyMutationPreview struct {
	cmdio.SingleMutation `yaml:",inline"`

	AppID    string             `json:"app_id" yaml:"app_id"`
	Current  *JourneyDefinition `json:"current,omitempty" yaml:"current,omitempty"`
	Proposed JourneyDefinition  `json:"proposed" yaml:"proposed"`
}

type journeyMutationTextCodec struct {
	actionLabel string
}

func (*journeyMutationTextCodec) Format() format.Format { return "text" }
func (*journeyMutationTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *journeyMutationTextCodec) Encode(w io.Writer, v any) error {
	switch m := v.(type) {
	case cmdio.SingleMutation:
		cmdio.Success(w, "%s critical user journey %q (id=%s)", c.actionLabel, m.Target.Name, m.Target.ID)
		return nil
	case journeyMutationPreview:
		return renderJourneyPreview(w, m)
	default:
		return fmt.Errorf("invalid data type for text codec: expected SingleMutation or journeyMutationPreview, got %T", v)
	}
}

func renderJourneyPreview(w io.Writer, p journeyMutationPreview) error {
	var b strings.Builder
	if p.Current == nil {
		fmt.Fprintf(&b, "Would create critical user journey %q for app %s (dry run)\n", p.Proposed.Name, p.AppID)
	} else {
		fmt.Fprintf(&b, "Would update critical user journey %q (id=%s) for app %s (dry run)\n", p.Proposed.Name, p.Target.ID, p.AppID)
		fmt.Fprintln(&b, "Note: updating a shared journey affects all users and recalculates historical results.")
	}

	if p.Current != nil {
		renderPreviewDiff(&b, *p.Current, p.Proposed)
	} else {
		fmt.Fprintf(&b, "  Name: %s\n", p.Proposed.Name)
		if p.Proposed.Description != nil && *p.Proposed.Description != "" {
			fmt.Fprintf(&b, "  Description: %s\n", *p.Proposed.Description)
		}
		fmt.Fprintf(&b, "  Window: %s (%ds)\n", formatWindowDuration(p.Proposed.effectiveWindowSeconds()), p.Proposed.effectiveWindowSeconds())
		fmt.Fprintf(&b, "  Steps (%d):\n", len(p.Proposed.Steps))
		for i, s := range p.Proposed.Steps {
			role := ""
			if i == 0 {
				role = " [start]"
			} else if i == len(p.Proposed.Steps)-1 {
				role = " [goal]"
			}
			fmt.Fprintf(&b, "    %d. [%s] %s%s\n", i+1, s.Type, s.DisplayLabel(), role)
		}
	}

	_, err := io.WriteString(w, b.String())
	return err
}

func renderPreviewDiff(b *strings.Builder, current, proposed JourneyDefinition) {
	changed := false
	if current.Name != proposed.Name {
		fmt.Fprintf(b, "  Name: %q -> %q\n", current.Name, proposed.Name)
		changed = true
	} else {
		fmt.Fprintf(b, "  Name: %q (unchanged)\n", proposed.Name)
	}

	curDesc := derefString(current.Description)
	propDesc := derefString(proposed.Description)
	if curDesc != propDesc {
		fmt.Fprintf(b, "  Description: %q -> %q\n", curDesc, propDesc)
		changed = true
	}

	curWin := current.effectiveWindowSeconds()
	propWin := proposed.effectiveWindowSeconds()
	if curWin != propWin {
		fmt.Fprintf(b, "  Window: %ds (%s) -> %ds (%s)\n", curWin, formatWindowDuration(curWin), propWin, formatWindowDuration(propWin))
		changed = true
	} else {
		fmt.Fprintf(b, "  Window: %ds (%s, unchanged)\n", propWin, formatWindowDuration(propWin))
	}

	stepsEqual := len(current.Steps) == len(proposed.Steps)
	if stepsEqual {
		for i := range current.Steps {
			if current.Steps[i] != proposed.Steps[i] {
				stepsEqual = false
				break
			}
		}
	}
	if !stepsEqual {
		changed = true
		fmt.Fprintf(b, "  Steps (%d -> %d):\n", len(current.Steps), len(proposed.Steps))
	} else {
		fmt.Fprintf(b, "  Steps (%d, unchanged):\n", len(proposed.Steps))
	}
	for i, s := range proposed.Steps {
		role := ""
		if i == 0 {
			role = " [start]"
		} else if i == len(proposed.Steps)-1 {
			role = " [goal]"
		}
		fmt.Fprintf(b, "    %d. [%s] %s%s\n", i+1, s.Type, s.DisplayLabel(), role)
	}
	if !changed {
		fmt.Fprintln(b, "  No fields change.")
	}
}

func derefString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---------------------------------------------------------------------------
// journeys create command
// ---------------------------------------------------------------------------

type createJourneyOpts struct {
	IO          cmdio.Options
	App         string
	File        string
	Name        string
	Description string
	Window      string
	Steps       []string
	DryRun      bool
}

func (o *createJourneyOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.App, "app", "", journeyAppFlagHelp)
	flags.StringVarP(&o.File, "filename", "f", "", "YAML or JSON file containing the journey definition (use - for stdin)")
	flags.StringVar(&o.Name, "name", "", "Journey name (inline mode; mutually exclusive with -f/--filename)")
	flags.StringVar(&o.Description, "description", "", "Optional journey description (inline mode; mutually exclusive with -f/--filename)")
	flags.StringVar(&o.Window, "window", "", "Completion window duration or seconds, e.g. 30m, 1h, or 1800 (inline mode; defaults to 30m)")
	flags.StringArrayVar(&o.Steps, "step", nil, journeyStepFlagHelp)
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate and show the resolved journey definition without creating it")
	o.IO.RegisterCustomCodec("text", &journeyMutationTextCodec{actionLabel: "Created"})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func changedJourneyInlineFlags(flags *pflag.FlagSet, names ...string) []string {
	var changed []string
	for _, name := range names {
		if flags.Changed(name) {
			changed = append(changed, "--"+name)
		}
	}
	return changed
}

func (o *createJourneyOpts) Validate(flags *pflag.FlagSet) error {
	o.App = strings.TrimSpace(o.App)
	o.File = strings.TrimSpace(o.File)
	if o.App == "" {
		return usageErrorf("--app is required")
	}
	inlineChanged := changedJourneyInlineFlags(flags, "name", "description", "window", "step")
	if o.File != "" && len(inlineChanged) > 0 {
		return usageErrorf("-f/--filename cannot be combined with %s", strings.Join(inlineChanged, ", "))
	}
	if o.File == "" && len(inlineChanged) == 0 {
		return usageErrorf("provide either -f/--filename or inline flags (--name and at least 2 --step flags)")
	}
	return o.IO.Validate()
}

func buildCreateJourneyInput(cmd *cobra.Command, opts *createJourneyOpts) (JourneyDefinition, string, error) {
	if opts.File != "" {
		input, err := readJourneyFromFile(opts.File, cmd.InOrStdin())
		if err != nil {
			return JourneyDefinition{}, "", err
		}
		if input.ID != "" {
			return JourneyDefinition{}, "", usageErrorf("create rejects files with an existing id (%s); remove id to create a new journey or use update", input.ID)
		}
		proposed := input.cloneEditable()
		if proposed.DefaultWindowSeconds == nil {
			win := journeyDefaultWindowSeconds
			proposed.DefaultWindowSeconds = &win
		}
		if err := validateJourneyDefinition(proposed); err != nil {
			return JourneyDefinition{}, "", err
		}
		return proposed, input.AppID, nil
	}

	windowSecs := journeyDefaultWindowSeconds
	if cmd.Flags().Changed("window") {
		var err error
		windowSecs, err = parseJourneyWindowFlag(opts.Window)
		if err != nil {
			return JourneyDefinition{}, "", err
		}
	}
	steps, err := parseJourneyStepFlags(opts.Steps)
	if err != nil {
		return JourneyDefinition{}, "", err
	}
	proposed := JourneyDefinition{
		Name:                 opts.Name,
		DefaultWindowSeconds: &windowSecs,
		Steps:                steps,
	}
	if cmd.Flags().Changed("description") && opts.Description != "" {
		d := opts.Description
		proposed.Description = &d
	}
	if err := validateJourneyDefinition(proposed); err != nil {
		return JourneyDefinition{}, "", err
	}
	return proposed, "", nil
}

func newCreateJourneyCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &createJourneyOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a critical user journey for a Frontend Observability app.",
		Long: `Create a new critical user journey for a Frontend Observability app from
inline --step flags or a YAML/JSON file (-f/--filename).

Create never updates an existing journey on name conflict. Step order
determines positions (1..N) and the goal (last step). If the completion window
is omitted, creation defaults to 1800 seconds (30m). Files containing a saved
id are rejected.

--dry-run validates the definition, resolves the app, and prints the resolved
definition without sending a write request. It cannot verify write permissions
or name uniqueness.`,
		Example: `  # Create a journey inline with --step flags.
  gcx frontend journeys create --app shop-42 \
    --name "Checkout with payment" \
    --window 30m \
    --step type=navigation,value=/cart \
    --step type=http_request,value=/api/payments,method=POST,result=success \
    --step type=custom_event,value=order_confirmed

  # Preview creation from a file without writing.
  gcx frontend journeys create --app shop-42 -f new-journey.yaml --dry-run

  # Create a journey from a file.
  gcx frontend journeys create --app shop-42 -f new-journey.yaml -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd.Flags()); err != nil {
				return err
			}

			// Validate definition inputs before making any network calls.
			proposed, fileAppID, err := buildCreateJourneyInput(cmd, opts)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			client, cfg, err := loadClient(ctx, loader)
			if err != nil {
				return err
			}

			target, err := resolveApp(ctx, newAppCRUD(client, cfg.Namespace), opts.App)
			if err != nil {
				return err
			}
			if fileAppID != "" && fileAppID != target.Spec.ID {
				return usageErrorf("journey file appId %q does not match resolved app %q (id=%s)", fileAppID, target.Spec.Name, target.Spec.ID)
			}

			if opts.DryRun {
				m := cmdio.NewSingleMutation("created", cmdio.MutationTarget{
					Kind: journeyKind,
					Name: proposed.Name,
				})
				m.DryRun = true
				preview := journeyMutationPreview{
					SingleMutation: m,
					AppID:          target.Spec.ID,
					Proposed:       proposed,
				}
				return opts.IO.Encode(cmd.OutOrStdout(), preview)
			}

			created, err := client.CreateJourney(ctx, target.Spec.ID, proposed)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("created", cmdio.MutationTarget{
				Kind: journeyKind,
				Name: created.Name,
				ID:   created.ID,
			})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	agent.MarkExperimental(cmd)
	return cmd
}

// ---------------------------------------------------------------------------
// journeys update command
// ---------------------------------------------------------------------------

type updateJourneyOpts struct {
	IO          cmdio.Options
	App         string
	File        string
	Name        string
	Description string
	Window      string
	Steps       []string
	DryRun      bool
	Force       bool
}

func (o *updateJourneyOpts) setup(flags *pflag.FlagSet) {
	flags.StringVar(&o.App, "app", "", journeyAppFlagHelp)
	flags.StringVarP(&o.File, "filename", "f", "", "YAML or JSON file containing the replacement journey definition (use - for stdin)")
	flags.StringVar(&o.Name, "name", "", "Replacement journey name (inline mode; preserves current if omitted)")
	flags.StringVar(&o.Description, "description", "", `Replacement journey description (inline mode; pass "" to clear)`)
	flags.StringVar(&o.Window, "window", "", "Replacement completion window duration or seconds (inline mode; preserves current if omitted)")
	flags.StringArrayVar(&o.Steps, "step", nil, journeyStepFlagHelp+" (inline mode; replaces full step list)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Show current and proposed definitions without applying the update")
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt before replacing the shared journey definition")
	o.IO.RegisterCustomCodec("text", &journeyMutationTextCodec{actionLabel: "Updated"})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func (o *updateJourneyOpts) Validate(flags *pflag.FlagSet) error {
	o.App = strings.TrimSpace(o.App)
	o.File = strings.TrimSpace(o.File)
	if o.App == "" {
		return usageErrorf("--app is required")
	}
	inlineChanged := changedJourneyInlineFlags(flags, "name", "description", "window", "step")
	if o.File != "" && len(inlineChanged) > 0 {
		return usageErrorf("-f/--filename cannot be combined with %s", strings.Join(inlineChanged, ", "))
	}
	if o.File == "" && len(inlineChanged) == 0 {
		return usageErrorf("provide either -f/--filename or at least one inline flag (--name, --description, --window, --step)")
	}
	return o.IO.Validate()
}

type preparedJourneyUpdate struct {
	fileInput       *JourneyDefinition
	inlineName      *string
	inlineDesc      *string
	inlineWindowSec *int
	inlineSteps     []JourneyStep
}

func prepareJourneyUpdateInput(cmd *cobra.Command, opts *updateJourneyOpts, journeyID string) (*preparedJourneyUpdate, error) {
	if opts.File != "" {
		input, err := readJourneyFromFile(opts.File, cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
		if input.ID != "" && input.ID != journeyID {
			return nil, usageErrorf("journey file id %q does not match target journey-id %q", input.ID, journeyID)
		}
		if err := validateJourneyUpdateFileInput(*input); err != nil {
			return nil, err
		}
		return &preparedJourneyUpdate{fileInput: input}, nil
	}

	prep := &preparedJourneyUpdate{}
	flags := cmd.Flags()
	if flags.Changed("name") {
		name := strings.TrimSpace(opts.Name)
		if name == "" {
			return nil, usageErrorf("journey name is required")
		}
		if len([]rune(name)) > journeyMaxNameLength {
			return nil, usageErrorf("journey name exceeds %d characters", journeyMaxNameLength)
		}
		n := opts.Name
		prep.inlineName = &n
	}
	if flags.Changed("description") {
		if len([]rune(opts.Description)) > journeyMaxDescriptionLength {
			return nil, usageErrorf("journey description exceeds %d characters", journeyMaxDescriptionLength)
		}
		d := opts.Description
		prep.inlineDesc = &d
	}
	if flags.Changed("window") {
		secs, err := parseJourneyWindowFlag(opts.Window)
		if err != nil {
			return nil, err
		}
		prep.inlineWindowSec = &secs
	}
	if flags.Changed("step") {
		steps, err := parseJourneyStepFlags(opts.Steps)
		if err != nil {
			return nil, err
		}
		prep.inlineSteps = steps
	}
	return prep, nil
}

func applyPreparedJourneyUpdate(current JourneyDefinition, prep *preparedJourneyUpdate) JourneyDefinition {
	if prep.fileInput != nil {
		return mergeJourneyUpdate(current, *prep.fileInput)
	}
	proposed := current.cloneEditable()
	if prep.inlineName != nil {
		proposed.Name = *prep.inlineName
	}
	if prep.inlineDesc != nil {
		if *prep.inlineDesc == "" {
			proposed.Description = nil
		} else {
			d := *prep.inlineDesc
			proposed.Description = &d
		}
	}
	if prep.inlineWindowSec != nil {
		w := *prep.inlineWindowSec
		proposed.DefaultWindowSeconds = &w
	}
	if prep.inlineSteps != nil {
		proposed.Steps = append([]JourneyStep(nil), prep.inlineSteps...)
	}
	return proposed
}

func newUpdateJourneyCommand(loader RESTConfigLoader) *cobra.Command {
	opts := &updateJourneyOpts{}
	cmd := &cobra.Command{
		Use:   "update <journey-id>",
		Short: "Replace a critical user journey definition for a Frontend Observability app.",
		Long: `Replace an existing critical user journey definition from inline flags or a
YAML/JSON file (-f/--filename).

Updating a journey affects all users of the app and recalculates historical
results using the new definition. Update never creates a missing journey.

In file mode, name and the complete ordered step list are required while
omitted description or defaultWindowSeconds values are preserved (set
description to "" to clear it). An exported updatedAt timestamp that no longer
matches the server revision is rejected so concurrent edits are not overwritten
silently. In inline mode, only the flags you pass are changed.

Use --dry-run to inspect the current and proposed definitions before writing.
Pass --force to skip interactive confirmation (required in agent mode and when
reading the definition from stdin with -f -).`,
		Example: `  # Preview a file replacement without writing.
  gcx frontend journeys update 17 --app shop-42 -f checkout.yaml --dry-run

  # Update the window and steps inline.
  gcx frontend journeys update 17 --app shop-42 --window 15m \
    --step type=navigation,value=/cart \
    --step type=custom_event,value=order_confirmed --dry-run

  # Apply non-interactively.
  gcx frontend journeys update 17 --app shop-42 -f checkout.yaml --force -o json`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(cmd.Flags()); err != nil {
				return err
			}

			journeyID, err := parsePositiveDecimalID(args[0], "journey-id")
			if err != nil {
				return err
			}

			// Validate file or inline flags statically before any network calls.
			prep, err := prepareJourneyUpdateInput(cmd, opts, journeyID)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			client, cfg, err := loadClient(ctx, loader)
			if err != nil {
				return err
			}

			target, err := resolveApp(ctx, newAppCRUD(client, cfg.Namespace), opts.App)
			if err != nil {
				return err
			}
			if prep.fileInput != nil && prep.fileInput.AppID != "" && prep.fileInput.AppID != target.Spec.ID {
				return usageErrorf("journey file appId %q does not match resolved app %q (id=%s)", prep.fileInput.AppID, target.Spec.Name, target.Spec.ID)
			}

			current, err := client.GetJourney(ctx, target.Spec.ID, journeyID)
			if err != nil {
				return err
			}

			if prep.fileInput != nil && prep.fileInput.UpdatedAt != nil && current.UpdatedAt != nil && !prep.fileInput.UpdatedAt.Equal(*current.UpdatedAt) {
				return fmt.Errorf(
					"faro: journey %s for app %s changed since export (file updatedAt=%s, server updatedAt=%s); re-export with \"gcx frontend journeys get %s --app %s -o yaml\" before updating",
					journeyID, target.Spec.ID,
					prep.fileInput.UpdatedAt.UTC().Format(time.RFC3339),
					current.UpdatedAt.UTC().Format(time.RFC3339),
					journeyID, opts.App,
				)
			}

			proposed := applyPreparedJourneyUpdate(*current, prep)
			if err := validateJourneyDefinition(proposed); err != nil {
				return err
			}

			if opts.DryRun {
				currentEditable := current.cloneEditable()
				m := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{
					Kind: journeyKind,
					Name: proposed.Name,
					ID:   journeyID,
				})
				m.DryRun = true
				preview := journeyMutationPreview{
					SingleMutation: m,
					AppID:          target.Spec.ID,
					Current:        &currentEditable,
					Proposed:       proposed,
				}
				return opts.IO.Encode(cmd.OutOrStdout(), preview)
			}

			if err := confirmJourneyUpdate(cmd, opts.File, opts.Force, target.Spec.GetResourceName(), current.Name, journeyID); err != nil {
				return err
			}

			updated, err := client.UpdateJourney(ctx, target.Spec.ID, journeyID, proposed)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{
				Kind: journeyKind,
				Name: updated.Name,
				ID:   updated.ID,
			})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	agent.MarkExperimental(cmd)
	return cmd
}

func mergeJourneyUpdate(current, input JourneyDefinition) JourneyDefinition {
	proposed := JourneyDefinition{
		Name:  input.Name,
		Steps: append([]JourneyStep(nil), input.Steps...),
	}
	switch {
	case input.Description == nil:
		if current.Description != nil && *current.Description != "" {
			d := *current.Description
			proposed.Description = &d
		}
	case *input.Description != "":
		d := *input.Description
		proposed.Description = &d
	default:
		// Explicit empty string clears the description.
		proposed.Description = nil
	}

	if input.DefaultWindowSeconds != nil {
		w := *input.DefaultWindowSeconds
		proposed.DefaultWindowSeconds = &w
	} else {
		w := current.effectiveWindowSeconds()
		proposed.DefaultWindowSeconds = &w
	}
	return proposed
}

func confirmJourneyUpdate(cmd *cobra.Command, file string, force bool, appLabel, journeyName, journeyID string) error {
	if file == "-" {
		bypass, err := providers.CheckDestructiveBypass(force)
		if err != nil {
			return err
		}
		if !bypass {
			return errors.New("cannot prompt for confirmation when reading the journey from stdin (-f -): pass --force to confirm replacing the shared journey definition")
		}
		return nil
	}

	prompt := fmt.Sprintf(
		"Update shared journey %q (id=%s) on app %s? This affects all users and recalculates historical results.",
		journeyName, journeyID, appLabel,
	)
	proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), force, prompt)
	if err != nil {
		return err
	}
	if !proceed {
		exitCode := gcxerrors.ExitCancelled
		return &gcxerrors.DetailedError{Summary: "journey update cancelled", ExitCode: &exitCode}
	}
	return nil
}

// ---------------------------------------------------------------------------
// journeys query command
// ---------------------------------------------------------------------------

type queryJourneyOpts struct {
	dsquery.TimeRangeOpts
	dsquery.ExploreLinkOpts

	IO         cmdio.Options
	App        string
	File       string
	Steps      []string
	Window     string
	Name       string
	View       string
	Datasource string
}

func (o *queryJourneyOpts) setup(flags *pflag.FlagSet) {
	o.SetupTimeFlags(flags)
	o.Setup(flags, "journey query")
	flags.StringVar(&o.App, "app", "", journeyAppFlagHelp)
	flags.StringVarP(&o.File, "filename", "f", "", "YAML or JSON file containing a local journey definition to measure without saving (use - for stdin)")
	flags.StringArrayVar(&o.Steps, "step", nil, journeyStepFlagHelp+" (ad-hoc query without saving)")
	flags.StringVar(&o.Window, "window", "", "Completion window duration or seconds for --step queries (defaults to 30m)")
	flags.StringVar(&o.Name, "name", "", "Optional label for --step queries")
	flags.StringVar(&o.View, "view", journeyViewFunnel, "Result view: funnel, summary, or trend")
	flags.StringVarP(&o.Datasource, "datasource", "d", "", "StarTree Pinot datasource UID (defaults to context datasources.pinot or auto-discovery)")
	o.IO.RegisterCustomCodec(cmdio.FormatTable, &journeyQueryTableCodec{})
	o.IO.DefaultFormat(cmdio.FormatTable)
	o.IO.BindFlags(flags)
}

func (o *queryJourneyOpts) Validate(flags *pflag.FlagSet, args []string, now time.Time) error {
	o.App = strings.TrimSpace(o.App)
	o.File = strings.TrimSpace(o.File)
	o.View = strings.ToLower(strings.TrimSpace(o.View))
	o.Datasource = strings.TrimSpace(o.Datasource)

	if o.App == "" {
		return usageErrorf("--app is required")
	}

	sources := 0
	if len(args) == 1 {
		sources++
	}
	if o.File != "" {
		sources++
	}
	if len(o.Steps) > 0 {
		sources++
	}
	if sources != 1 {
		return usageErrorf("specify exactly one journey source: <journey-id>, -f/--filename, or repeatable --step flags")
	}
	if len(args) == 1 {
		if _, err := parsePositiveDecimalID(args[0], "journey-id"); err != nil {
			return err
		}
	}
	if len(o.Steps) == 0 {
		if extra := changedJourneyInlineFlags(flags, "window", "name"); len(extra) > 0 {
			return usageErrorf("%s can only be used with --step", strings.Join(extra, ", "))
		}
	}

	switch o.View {
	case journeyViewFunnel, journeyViewSummary, journeyViewTrend:
	default:
		return usageErrorf("invalid --view %q; use funnel, summary, or trend", o.View)
	}

	if err := o.ValidateTimeRangeAt(now); err != nil {
		return usageErrorf("%v", err)
	}
	if !o.IsRange() {
		return usageErrorf("--since or --from/--to is required")
	}

	return o.IO.Validate()
}

func validateJourneyTimeBounds(start, end, now time.Time) error {
	if !end.After(start) {
		return usageErrorf("time range must be positive (from %s must be before to %s)", start.UTC().Format(time.RFC3339), end.UTC().Format(time.RFC3339))
	}
	maxSpan := journeyMaxRetentionDays*24*time.Hour + journeyRetentionClockSkewPad
	if end.Sub(start) > maxSpan {
		return usageErrorf("time range spans %s, exceeding the %d-day Frontend Observability CUJ retention window", end.Sub(start).Round(time.Minute), journeyMaxRetentionDays)
	}
	if now.Sub(start) > maxSpan {
		return usageErrorf("start time %s is outside the %d-day Frontend Observability CUJ retention window", start.UTC().Format(time.RFC3339), journeyMaxRetentionDays)
	}
	return nil
}

func checkJourneyAppEligibility(app FaroApp) error {
	if ds := strings.ToLower(strings.TrimSpace(app.datasource)); ds != "" && ds != datasourcePinot {
		return fmt.Errorf(
			"faro: app %q (id=%s) uses the %q telemetry backend, not %q; critical user journey analytics require the Frontend Observability columnar (Pinot) backend",
			app.Name, app.ID, ds, datasourcePinot,
		)
	}
	return nil
}

type preparedQuerySource struct {
	savedJourneyID string
	draftDef       *JourneyDefinition
	fileAppID      string
}

// prepareJourneyQuerySource validates file or --step draft definitions
// statically before any network calls (app resolution or datasource discovery).
func prepareJourneyQuerySource(cmd *cobra.Command, opts *queryJourneyOpts, args []string) (*preparedQuerySource, error) {
	if len(args) == 1 {
		id, err := parsePositiveDecimalID(args[0], "journey-id")
		if err != nil {
			return nil, err
		}
		return &preparedQuerySource{savedJourneyID: id}, nil
	}

	if opts.File != "" {
		raw, err := readJourneyFromFile(opts.File, cmd.InOrStdin())
		if err != nil {
			return nil, err
		}
		if raw.ID != "" && raw.DefaultWindowSeconds == nil {
			return nil, usageErrorf("journey file includes saved id %q but omits defaultWindowSeconds; include the effective window explicitly so a non-default window is not silently replaced with %ds", raw.ID, journeyDefaultWindowSeconds)
		}
		def := raw.cloneEditable()
		if def.DefaultWindowSeconds == nil {
			win := journeyDefaultWindowSeconds
			def.DefaultWindowSeconds = &win
		}
		if err := validateJourneyDefinition(def); err != nil {
			return nil, err
		}
		return &preparedQuerySource{draftDef: &def, fileAppID: raw.AppID}, nil
	}

	windowSecs := journeyDefaultWindowSeconds
	if cmd.Flags().Changed("window") {
		var err error
		windowSecs, err = parseJourneyWindowFlag(opts.Window)
		if err != nil {
			return nil, err
		}
	}
	steps, err := parseJourneyStepFlags(opts.Steps)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = journeyDefaultName
	}
	def := JourneyDefinition{
		Name:                 name,
		DefaultWindowSeconds: &windowSecs,
		Steps:                steps,
	}
	if err := validateJourneyDefinition(def); err != nil {
		return nil, err
	}
	return &preparedQuerySource{draftDef: &def}, nil
}

func resolveJourneyQueryDefinition(
	ctx context.Context,
	client *Client,
	app FaroApp,
	src *preparedQuerySource,
) (JourneyDefinition, string, error) {
	if src.draftDef == nil {
		saved, err := client.GetJourney(ctx, app.ID, src.savedJourneyID)
		if err != nil {
			return JourneyDefinition{}, "", err
		}
		return *saved, "saved", nil
	}
	if src.fileAppID != "" && src.fileAppID != app.ID {
		return JourneyDefinition{}, "", usageErrorf("journey file appId %q does not match resolved app %q (id=%s)", src.fileAppID, app.Name, app.ID)
	}
	return *src.draftDef, "draft", nil
}

func newQueryJourneyCommand(loader journeyQueryConfigLoader) *cobra.Command {
	opts := &queryJourneyOpts{}
	cmd := &cobra.Command{
		Use:   "query [<journey-id>]",
		Short: "Query critical user journey metrics against Pinot telemetry.",
		Long: `Measure a saved critical user journey, a local draft file, or inline --step
flags against Frontend Observability Pinot telemetry.

Provide exactly one source: positional <journey-id>, -f/--filename, or
repeatable --step flags. File and --step queries read real telemetry without
saving a journey. Files containing a saved id must include defaultWindowSeconds
so a non-default window is never silently replaced with 30 minutes.

Views:
  funnel   Step-by-step ordered progression (default)
  summary  Entrants, completions, incomplete count, p75 duration, and errors
  trend    Entry-time bucketed conversion over time (at most 120 buckets)

The completion window limits how far apart matching steps can occur per session;
the time range (--since or --from/--to) bounds which events are scanned and must
fall within the 30-day public-preview retention window. -d/--datasource selects
a StarTree Pinot datasource UID (defaulting to context datasources.pinot or
single-match auto-discovery).`,
		Example: `  # Measure a saved journey's step funnel over the last 24 hours.
  gcx frontend journeys query 17 --app shop-42 --since 1d

  # Measure an ad-hoc 2-step funnel inline without creating a file.
  gcx frontend journeys query --app shop-42 --since 1d --window 30m \
    --step type=navigation,value=/cart \
    --step type=http_request,value=/api/payments,method=POST,result=success

  # Measure a local draft file before updating the shared journey.
  gcx frontend journeys query --app shop-42 -f checkout.yaml --since 1d

  # Fetch whole-journey summary KPIs as JSON.
  gcx frontend journeys query 17 --app shop-42 --since 7d --view summary -o json

  # Inspect conversion trend and print an Explore link.
  gcx frontend journeys query 17 --app shop-42 --since 7d --view trend --share-link`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			now := journeyNow()
			if err := opts.Validate(cmd.Flags(), args, now); err != nil {
				return err
			}

			start, end, err := opts.ParseTimeRange(now)
			if err != nil {
				return usageErrorf("%v", err)
			}
			start = start.UTC()
			end = end.UTC()
			if err := validateJourneyTimeBounds(start, end, now); err != nil {
				return err
			}

			// Validate draft files / --step flags statically before any network I/O.
			src, err := prepareJourneyQuerySource(cmd, opts, args)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			cfgCtx, cfg, err := dsquery.LoadContextAndConfig(ctx, loader)
			if err != nil {
				return fmt.Errorf("failed to load REST config for faro: %w", err)
			}

			faroClient, err := NewClient(cfg)
			if err != nil {
				return fmt.Errorf("failed to create faro client: %w", err)
			}

			target, err := resolveApp(ctx, newAppCRUD(faroClient, cfg.Namespace), opts.App)
			if err != nil {
				return err
			}
			if err := checkJourneyAppEligibility(target.Spec); err != nil {
				return err
			}

			dsUID, dsType, err := dsquery.ResolveValidateAndSaveDatasource(ctx, loader, opts.Datasource, cfgCtx, cfg, datasourcePinot)
			if err != nil {
				return err
			}

			def, source, err := resolveJourneyQueryDefinition(ctx, faroClient, target.Spec, src)
			if err != nil {
				return err
			}

			runner, err := newJourneyPinotRunner(cfg)
			if err != nil {
				return fmt.Errorf("failed to create pinot client: %w", err)
			}

			funnel, summary, trend, executed, err := executeJourneyQueryView(ctx, runner, dsUID, target.Spec.ID, def, opts.View, start, end)
			if err != nil {
				return err
			}

			result := JourneyQueryResult{
				Type:                 journeyQueryResultType,
				SchemaVersion:        journeyResultSchemaVersion,
				AppID:                target.Spec.ID,
				AppName:              target.Spec.Name,
				Source:               source,
				JourneyName:          def.Name,
				DefaultWindowSeconds: def.effectiveWindowSeconds(),
				DatasourceUID:        dsUID,
				From:                 start,
				To:                   end,
				View:                 opts.View,
				Funnel:               funnel,
				Summary:              summary,
				Trend:                trend,
			}
			if source == "saved" {
				result.JourneyID = def.ID
			}

			var exploreURL string
			if opts.Enabled() {
				exploreURL = buildJourneyExploreURL(cfg.GrafanaURL, dsquery.OrgID(cfgCtx), dsUID, dsType, start, end, executed)
			}
			unavailMsg, openErrMsg := dsquery.ExploreMessages("journey query")
			return dsquery.EncodeAndHandleExplore(
				cmd,
				func() error { return opts.IO.Encode(cmd.OutOrStdout(), result) },
				opts.ExploreLinkOpts,
				dsquery.ExploreLink{
					URL:            exploreURL,
					UnavailableMsg: unavailMsg,
					FailedOpenMsg:  openErrMsg,
				},
			)
		},
	}
	opts.setup(cmd.Flags())
	agent.MarkExperimental(cmd)
	return cmd
}

// ---------------------------------------------------------------------------
// Human table codec for query-journey
// ---------------------------------------------------------------------------

type journeyQueryTableCodec struct{}

func (*journeyQueryTableCodec) Format() format.Format { return cmdio.FormatTable }
func (*journeyQueryTableCodec) Decode(io.Reader, any) error {
	return errors.New("table codec does not support decoding")
}

func (*journeyQueryTableCodec) Encode(w io.Writer, v any) error {
	res, ok := v.(JourneyQueryResult)
	if !ok {
		return fmt.Errorf("invalid data type for table codec: expected JourneyQueryResult, got %T", v)
	}

	switch res.View {
	case journeyViewFunnel:
		if res.Funnel == nil {
			return errors.New("missing funnel view data")
		}
		tb := style.NewTable("STEP", "EVENT", "REACHED", "% OF STARTS", "% OF PREVIOUS", "LOST TO NEXT")
		for _, s := range res.Funnel.Steps {
			tb.Row(
				strconv.Itoa(s.Step),
				s.Event,
				strconv.FormatInt(s.Reached, 10),
				formatOptionalPct(s.PercentOfStarts),
				formatOptionalPct(s.PercentOfPrevious),
				strconv.FormatInt(s.LostToNext, 10),
			)
		}
		if err := tb.Render(w); err != nil {
			return err
		}
		if res.Funnel.Incomplete > 0 {
			_, err := fmt.Fprintf(w, "\nNote: %d incomplete start(s) may include sessions still within their %s completion window.\n",
				res.Funnel.Incomplete, formatWindowDuration(res.DefaultWindowSeconds))
			return err
		}
		return nil

	case journeyViewSummary:
		if res.Summary == nil {
			return errors.New("missing summary view data")
		}
		s := res.Summary
		tb := style.NewTable("METRIC", "VALUE")
		tb.Row("Entrants", strconv.FormatInt(s.Entrants, 10))
		tb.Row("Completed", strconv.FormatInt(s.Completed, 10))
		tb.Row("Incomplete", strconv.FormatInt(s.Incomplete, 10))
		tb.Row("Completion rate", formatOptionalPctWithSuffix(s.CompletionRate))
		tb.Row("p75 duration", formatOptionalSeconds(s.P75DurationSeconds))
		tb.Row("Errors in journey", strconv.FormatInt(s.ErrorCount, 10))
		tb.Row("Error sessions", strconv.FormatInt(s.ErrorSessions, 10))
		tb.Row("Error rate", formatOptionalPctWithSuffix(s.ErrorRate))
		if err := tb.Render(w); err != nil {
			return err
		}
		if s.Incomplete > 0 {
			_, err := fmt.Fprintf(w, "\nNote: Incomplete = entrants - completed and may include sessions still within their %s completion window.\n",
				formatWindowDuration(res.DefaultWindowSeconds))
			return err
		}
		return nil

	case journeyViewTrend:
		if res.Trend == nil {
			return errors.New("missing trend view data")
		}
		if len(res.Trend.Buckets) == 0 {
			_, err := fmt.Fprintf(w, "No journey starts found (interval: %s).\n", res.Trend.Interval)
			return err
		}
		tb := style.NewTable("TIME", "ENTRANTS", "COMPLETIONS", "CONVERSION %", "STATUS")
		for _, b := range res.Trend.Buckets {
			status := "complete"
			if b.Provisional {
				status = "provisional"
			}
			tb.Row(
				b.Time.UTC().Format(time.RFC3339),
				strconv.FormatInt(b.Entrants, 10),
				strconv.FormatInt(b.Completions, 10),
				formatOptionalPct(b.ConversionRate),
				status,
			)
		}
		if err := tb.Render(w); err != nil {
			return err
		}
		if res.Trend.HasProvisional {
			_, err := fmt.Fprintf(w, "\nNote: %s (interval: %s)\n", res.Trend.ProvisionalNote, res.Trend.Interval)
			return err
		}
		return nil

	default:
		return fmt.Errorf("unsupported view %q", res.View)
	}
}

func formatWindowDuration(seconds int) string {
	switch {
	case seconds > 0 && seconds%3600 == 0:
		return fmt.Sprintf("%dh", seconds/3600)
	case seconds > 0 && seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}

func formatOptionalPct(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func formatOptionalPctWithSuffix(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64) + "%"
}

func formatOptionalSeconds(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64) + "s"
}
