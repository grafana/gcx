package checks

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/synth/smcfg"
	"github.com/grafana/gcx/internal/query/loki"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/style"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Commands returns the checks command group with CRUD subcommands.
func Commands(loader smcfg.AdHocLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "checks",
		Short:   "Manage Synthetic Monitoring checks.",
		Aliases: []string{"check"},
	}
	cmd.AddCommand(
		newListCommand(loader),
		newGetCommand(loader),
		newCreateCommand(loader),
		newUpdateCommand(loader),
		newDeleteCommand(loader),
		newStatusCommand(loader),
		newTimelineCommand(loader),
		newTestCommand(loader),
	)
	return cmd
}

// ---------------------------------------------------------------------------
// list
// ---------------------------------------------------------------------------

type listOpts struct {
	IO         cmdio.Options
	Labels     []string
	JobPattern string
	Limit      int64
}

func (o *listOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, CheckTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.StringArrayVar(&o.Labels, "label", nil, "Filter by label key=value (repeatable, e.g. --label env=prod)")
	flags.StringVar(&o.JobPattern, "job", "", "Filter by job name glob pattern (e.g. --job 'shopk8s-*')")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newListCommand(loader smcfg.Loader) *cobra.Command {
	opts := &listOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List Synthetic Monitoring checks.",
		Example: `  # List all checks.
  gcx synthetic-monitoring checks list

  # Filter by job glob.
  gcx synthetic-monitoring checks list --job 'shopk8s-*'

  # Filter by label.
  gcx synthetic-monitoring checks list --label env=prod`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			labelMap, err := ParseLabelFlags(opts.Labels)
			if err != nil {
				return err
			}
			filter := &CheckFilter{Labels: labelMap, JobPattern: opts.JobPattern}
			if err := filter.Validate(); err != nil {
				return err
			}

			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObjs, err := crud.List(ctx, opts.Limit)
			if err != nil {
				return err
			}

			codec, err := opts.IO.Codec()
			if err != nil {
				return err
			}

			// Build Check list for table codecs, applying filters.
			checkList := make([]Check, 0, len(typedObjs))
			for i := range typedObjs {
				cr := typedObjs[i].Spec
				c := Check{
					ID:               cr.checkID,
					Job:              cr.Job,
					Target:           cr.Target,
					Frequency:        cr.Frequency,
					Offset:           cr.Offset,
					Timeout:          cr.Timeout,
					Enabled:          cr.Enabled,
					Labels:           cr.Labels,
					Settings:         cr.Settings,
					BasicMetricsOnly: cr.BasicMetricsOnly,
					AlertSensitivity: cr.AlertSensitivity,
					Probes:           []int64{},
				}
				if filter.MatchCheck(c) {
					checkList = append(checkList, c)
				}
			}

			if codec.Format() == "table" || codec.Format() == "wide" {
				return codec.Encode(cmd.OutOrStdout(), checkList)
			}

			// For yaml/json output, marshal typed objects that pass the filter.
			objs := make([]unstructured.Unstructured, 0, len(typedObjs))
			for _, typedObj := range typedObjs {
				cr := typedObj.Spec
				c := Check{
					ID:     cr.checkID,
					Job:    cr.Job,
					Target: cr.Target,
					Labels: cr.Labels,
				}
				if !filter.MatchCheck(c) {
					continue
				}
				objData, err := json.Marshal(typedObj)
				if err != nil {
					return fmt.Errorf("marshaling typed object: %w", err)
				}
				var obj unstructured.Unstructured
				if err := json.Unmarshal(objData, &obj); err != nil {
					return fmt.Errorf("unmarshaling to unstructured: %w", err)
				}
				objs = append(objs, obj)
			}
			return opts.IO.Encode(cmd.OutOrStdout(), objs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// CheckTable declares the synthetic check table. The wide columns are the
// narrow ones plus four, so one declaration serves both formats.
func CheckTable() cmdio.Table[Check] {
	return cmdio.Table[Check]{
		Columns: []cmdio.Column[Check]{
			{Header: "NAME", Content: checkDisplayName},
			{Header: "JOB", Content: func(c Check) string { return c.Job }},
			{Header: "TARGET", Content: func(c Check) string { return c.Target }},
			{Header: "TYPE", Content: func(c Check) string { return c.Settings.CheckType() }},
			{Header: "ENABLED", Visible: cmdio.WideOnly, Content: func(c Check) string { return strconv.FormatBool(c.Enabled) }},
			{Header: "FREQ", Visible: cmdio.WideOnly, Content: func(c Check) string { return fmt.Sprintf("%ds", c.Frequency/1000) }},
			{Header: "TIMEOUT", Visible: cmdio.WideOnly, Content: func(c Check) string { return fmt.Sprintf("%ds", c.Timeout/1000) }},
			{Header: "PROBES", Visible: cmdio.WideOnly, Content: func(c Check) string { return strconv.Itoa(len(c.Probes)) }},
		},
	}
}

// ---------------------------------------------------------------------------
// get
// ---------------------------------------------------------------------------

type getOpts struct {
	IO           cmdio.Options
	ShowStatus   bool
	DecodeScript bool
}

func (o *getOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, CheckTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)

	flags.BoolVar(&o.ShowStatus, "show-status", false, "Query and display the check's current execution status (reachability) from the Synthetic Monitoring datasource")
	flags.BoolVar(&o.DecodeScript, "decode-script", false, "Decode a scripted/browser check's base64 script to plaintext (yaml/json output only, for editing and 'checks update')")
}

func newGetCommand(loader smcfg.StatusLoader) *cobra.Command {
	opts := &getOpts{}
	cmd := &cobra.Command{
		Use:   "get NAME",
		Short: "Get a single Synthetic Monitoring check.",
		Example: `  # Get check by resource name (from 'gcx synthetic-monitoring checks list').
  gcx synthetic-monitoring checks get grafana-instance-health-5594

  # Get check by numeric ID.
  gcx synthetic-monitoring checks get 5594

  # Get check with current execution status.
  gcx synthetic-monitoring checks get grafana-instance-health-5594 --show-status

  # Get a scripted/browser check with a readable script, ready to edit and 'checks update'.
  gcx synthetic-monitoring checks get grafana-instance-health-5594 --decode-script -o yaml > check.yaml`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			// Accept both slug-id names and bare numeric IDs.
			name := args[0]
			if _, ok := extractIDFromSlug(name); !ok {
				return fmt.Errorf("invalid check name %q: must be a resource name (e.g. grafana-instance-health-5594) or numeric ID", name)
			}

			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			typedObj, err := crud.Get(ctx, name)
			if err != nil {
				return err
			}

			codec, err := opts.IO.Codec()
			if err != nil {
				return err
			}

			cr := typedObj.Spec
			c := Check{
				ID:               cr.checkID,
				Job:              cr.Job,
				Target:           cr.Target,
				Frequency:        cr.Frequency,
				Offset:           cr.Offset,
				Timeout:          cr.Timeout,
				Enabled:          cr.Enabled,
				Labels:           cr.Labels,
				Settings:         cr.Settings,
				BasicMetricsOnly: cr.BasicMetricsOnly,
				AlertSensitivity: cr.AlertSensitivity,
				Probes:           []int64{},
			}

			// Pattern 13: --show-status always fetches the execution status,
			// regardless of the output format — codecs control display, not
			// data acquisition. A fetch failure is a diagnostic, not the
			// result: stderr keeps it out of the stdout document/table.
			var info checkStatusInfo
			if opts.ShowStatus {
				info, err = queryCheckStatus(ctx, loader, c.Job, c.Target, c.AlertSensitivity)
				if err != nil {
					cmdio.Warning(cmd.ErrOrStderr(), "could not retrieve execution status: %v", err)
				}
			}

			if codec.Format() == "table" || codec.Format() == "wide" {
				if opts.DecodeScript {
					cmdio.Warning(cmd.ErrOrStderr(), "--decode-script has no effect on table output; use -o yaml or -o json")
				}
				return encodeGetTable(cmd.OutOrStdout(), c, info, codec.Format() == "wide")
			}

			// For yaml/json, use the typed object.
			objData, err := json.Marshal(typedObj)
			if err != nil {
				return fmt.Errorf("marshaling typed object: %w", err)
			}
			var obj unstructured.Unstructured
			if err := json.Unmarshal(objData, &obj); err != nil {
				return fmt.Errorf("unmarshaling to unstructured: %w", err)
			}

			if opts.DecodeScript {
				decodeScriptInSpec(&obj)
			}
			// Merge the fetched status into the structured output as an
			// optional top-level status member carrying the same data the
			// table's STATUS/SUCCESS columns render. Absent when
			// --show-status was not set or the status fetch failed.
			if info.Status != "" {
				status := map[string]any{"status": info.Status}
				if info.Success != nil {
					status["success"] = *info.Success
				}
				obj.Object["status"] = status
			}
			return opts.IO.Encode(cmd.OutOrStdout(), &obj)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// create
// ---------------------------------------------------------------------------

// actionValidated is the result action reported by `create`/`update --dry-run`:
// the check was validated by the SM API and nothing was persisted.
const actionValidated = "validated"

type createOpts struct {
	IO              cmdio.Options
	File            string
	ShowStatus      bool
	ValidateTargets bool
	DryRun          bool
	Script          string
}

func (o *createOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the check manifest (YAML)")
	flags.BoolVar(&o.ShowStatus, "show-status", false, "Query and display check status after creation")
	flags.BoolVar(&o.ValidateTargets, "validate-targets", false, "Pre-flight HTTP HEAD request for HTTP check targets (warning only)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate the check with the Synthetic Monitoring API without creating it")
	flags.StringVar(&o.Script, "script", "", "JavaScript file to use as the script of a scripted or browser check (replaces settings.<type>.script in the manifest; base64-encoded for you)")
	// The create result flows through the codec system: the default text
	// codec reproduces the historical lines byte-for-byte; agent mode and
	// explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &checkCreateCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func (o *createOpts) Validate() error {
	if o.File == "" {
		return errors.New("--filename/-f is required")
	}
	if o.DryRun && o.ShowStatus {
		return errors.New("--dry-run cannot be combined with --show-status: no check is created")
	}
	return o.IO.Validate()
}

// checkCreateResult is the finite result document for `checks create`. It is
// bespoke because the server-assigned check ID and slug-id resource name only
// surface here (plus the file rewrite), so the shape carries its own
// discriminators.
type checkCreateResult struct {
	Type          string `json:"type" yaml:"type"`
	SchemaVersion string `json:"schema_version" yaml:"schema_version"`
	Action        string `json:"action" yaml:"action"`
	Job           string `json:"job" yaml:"job"`
	ID            int64  `json:"id" yaml:"id"`
	// Name is the slug-id resource name used by get/update/delete. Empty (and
	// omitted) for a dry-run, where nothing was created.
	Name string `json:"name,omitempty" yaml:"name,omitempty"`
	// Status is the post-create execution status (--show-status only).
	Status string `json:"status,omitempty" yaml:"status,omitempty"`
}

// checkCreateCodec is the human "text" codec for checkCreateResult values:
// exactly the lines create has always printed on stdout.
type checkCreateCodec struct{}

func (c *checkCreateCodec) Format() format.Format { return "text" }

func (c *checkCreateCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *checkCreateCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(checkCreateResult)
	if !ok {
		return errors.New("invalid data type for check create codec: expected checkCreateResult")
	}
	if r.Action == actionValidated {
		cmdio.Success(w, "Check %q is valid (dry-run: nothing was created)", r.Job)
		return nil
	}
	cmdio.Success(w, "Created check %q (id=%d)", r.Job, r.ID)
	if r.Status != "" {
		cmdio.Info(w, "status: %s", r.Status)
	}
	return nil
}

func newCreateCommand(loader smcfg.StatusLoader) *cobra.Command {
	opts := &createOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a Synthetic Monitoring check from a file.",
		Long: `Create a Synthetic Monitoring check from a file.

Note: checks incur Grafana Cloud usage — each test execution is billed, and
check results are stored as metrics and logs, which count toward your metrics
and logs usage. See ` + docs.SyntheticMonitoringInvoice + `.`,
		Example: `  # Create a check from a YAML file.
  gcx synthetic-monitoring checks create -f check.yaml

  # Create and show resulting status.
  gcx synthetic-monitoring checks create -f check.yaml --show-status

  # Validate HTTP target before creating.
  gcx synthetic-monitoring checks create -f check.yaml --validate-targets

  # Validate with the Synthetic Monitoring API without creating anything.
  gcx synthetic-monitoring checks create -f check.yaml --dry-run

  # Create a scripted or browser check with the script read from a JavaScript file.
  gcx synthetic-monitoring checks create -f browser-check.yaml --script tests/browser.js`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			// Read the manifest and apply --script before any API call so a
			// bad script input fails fast, as a usage error.
			spec, err := loadCheckSpec(cmd, opts.File, opts.Script)
			if err != nil {
				return err
			}

			// Fetch probe info for validation and offline probe warning.
			probeIDMap, probeOnlineMap, err := FetchProbeInfo(ctx, loader)
			if err != nil {
				return err
			}

			// Client-side validation before hitting the API.
			if errs := ValidateCheckSpec(spec, probeIDMap); len(errs) > 0 {
				return fmt.Errorf("check validation failed:\n  - %s", strings.Join(errs, "\n  - "))
			}

			// Warn if all probes are offline. Advisory diagnostics go to
			// stderr — stdout is reserved for the result document.
			if AllProbesOffline(spec.Probes, probeOnlineMap) {
				cmdio.Warning(cmd.ErrOrStderr(), "all probes for check %q are offline — results will report NODATA", spec.Job)
			}

			// Optional HTTP target pre-flight.
			if opts.ValidateTargets {
				if err := ValidateHTTPTarget(ctx, spec.Settings.CheckType(), spec.Target, 5*time.Second); err != nil {
					cmdio.Warning(cmd.ErrOrStderr(), "target validation: %v", err)
				}
			}

			if opts.DryRun {
				client, err := newSMClient(ctx, loader)
				if err != nil {
					return err
				}
				if err := validateRemote(ctx, client, cmd.ErrOrStderr(), spec, 0); err != nil {
					return err
				}
				// Nothing is created, so there is no ID and no resource name:
				// both stay zero rather than carry a value get/update/delete
				// would reject.
				return opts.IO.Encode(cmd.OutOrStdout(), checkCreateResult{
					Type:          "gcx.synth.check_create",
					SchemaVersion: "1",
					Action:        actionValidated,
					Job:           spec.Job,
				})
			}

			crud, namespace, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			cr := checkResource{
				CheckSpec: *spec,
				name:      slugifyJob(spec.Job),
				checkID:   0,
			}
			typedObj := &adapter.TypedObject[checkResource]{Spec: cr}
			typedObj.SetName(cr.name)
			typedObj.SetNamespace(namespace)

			created, err := crud.Create(ctx, typedObj)
			if err != nil {
				return fmt.Errorf("creating check %q: %w", spec.Job, err)
			}

			result := checkCreateResult{
				Type:          "gcx.synth.check_create",
				SchemaVersion: "1",
				Action:        "created",
				Job:           spec.Job,
				ID:            created.Spec.checkID,
				Name:          created.Spec.name,
			}

			// Write back the slug-id composite name so subsequent updates use the correct resource name.
			if err := updateNameInFile(opts.File, created.Spec.name); err != nil {
				cmdio.Warning(cmd.ErrOrStderr(), "check created but could not update %s: %v", opts.File, err)
			}

			if opts.ShowStatus {
				info, err := queryCheckStatus(ctx, loader, spec.Job, spec.Target, spec.AlertSensitivity)
				if err != nil {
					cmdio.Warning(cmd.ErrOrStderr(), "could not retrieve check status: %v", err)
				} else {
					result.Status = info.Status
				}
			}

			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// update
// ---------------------------------------------------------------------------

type updateOpts struct {
	IO              cmdio.Options
	File            string
	ShowStatus      bool
	ValidateTargets bool
	DryRun          bool
	Script          string
}

func (o *updateOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the check manifest (YAML)")
	flags.BoolVar(&o.ShowStatus, "show-status", false, "Query and display the previous check status after update")
	flags.BoolVar(&o.ValidateTargets, "validate-targets", false, "Pre-flight HTTP HEAD request for HTTP check targets (warning only)")
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate the check with the Synthetic Monitoring API without updating it")
	flags.StringVar(&o.Script, "script", "", "JavaScript file to use as the script of a scripted or browser check (replaces settings.<type>.script in the manifest; base64-encoded for you)")
	// The update result flows through the codec system: the default text
	// codec reproduces the historical line byte-for-byte; agent mode and
	// explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &checkUpdateCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func (o *updateOpts) Validate() error {
	if o.File == "" {
		return errors.New("--filename/-f is required")
	}
	if o.DryRun && o.ShowStatus {
		return errors.New("--dry-run cannot be combined with --show-status: no check is updated")
	}
	return o.IO.Validate()
}

// checkUpdateResult is the finite result document for `checks update`.
type checkUpdateResult struct {
	Type          string `json:"type" yaml:"type"`
	SchemaVersion string `json:"schema_version" yaml:"schema_version"`
	Action        string `json:"action" yaml:"action"`
	Job           string `json:"job" yaml:"job"`
	ID            int64  `json:"id" yaml:"id"`
	// Name is the slug-id resource name used by get/update/delete.
	Name string `json:"name" yaml:"name"`
	// PreviousStatus is the pre-update execution status (--show-status only).
	PreviousStatus string `json:"previous_status,omitempty" yaml:"previous_status,omitempty"`
}

// checkUpdateCodec is the human "text" codec for checkUpdateResult values:
// exactly the line update has always printed on stdout.
type checkUpdateCodec struct{}

func (c *checkUpdateCodec) Format() format.Format { return "text" }

func (c *checkUpdateCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *checkUpdateCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(checkUpdateResult)
	if !ok {
		return errors.New("invalid data type for check update codec: expected checkUpdateResult")
	}
	if r.Action == actionValidated {
		cmdio.Success(w, "Check %q (id=%d) is valid (dry-run: nothing was updated)", r.Job, r.ID)
		return nil
	}
	if r.PreviousStatus != "" {
		cmdio.Success(w, "Updated check %q (id=%d) — previous status: %s", r.Job, r.ID, r.PreviousStatus)
	} else {
		cmdio.Success(w, "Updated check %q (id=%d)", r.Job, r.ID)
	}
	return nil
}

func newUpdateCommand(loader smcfg.StatusLoader) *cobra.Command {
	opts := &updateOpts{}
	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Update a Synthetic Monitoring check from a file.",
		Long: `Update a Synthetic Monitoring check from a file.

Note: frequency and probe changes affect billable usage — each test execution
is billed, and check results are stored as metrics and logs, which count
toward your metrics and logs usage. See ` + docs.SyntheticMonitoringInvoice + `.`,
		Example: `  # Update a check using its resource name.
  gcx synthetic-monitoring checks update web-check-1234 -f check.yaml

  # Update and show previous status.
  gcx synthetic-monitoring checks update web-check-1234 -f check.yaml --show-status

  # Validate the update with the Synthetic Monitoring API without applying it.
  gcx synthetic-monitoring checks update web-check-1234 -f check.yaml --dry-run

  # Replace the script of a scripted or browser check from a JavaScript file.
  gcx synthetic-monitoring checks update web-check-1234 -f browser-check.yaml --script tests/browser.js`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()
			name := args[0]

			// Extract numeric ID from the resource name (e.g. "web-check-1234" → 1234).
			checkID, ok := extractIDFromSlug(name)
			if !ok || checkID == 0 {
				return fmt.Errorf("could not extract numeric check ID from name %q — use the resource name from 'gcx synthetic-monitoring checks list'", name)
			}

			// Read the manifest and apply --script before any API call so a
			// bad script input fails fast, as a usage error.
			spec, err := loadCheckSpec(cmd, opts.File, opts.Script)
			if err != nil {
				return err
			}

			// A dry-run must not report success for a check that cannot be
			// updated, so existence is checked before any validation.
			var dryRunClient *Client
			if opts.DryRun {
				var err error
				dryRunClient, err = newSMClient(ctx, loader)
				if err != nil {
					return err
				}
				if _, err := dryRunClient.Get(ctx, checkID); err != nil {
					if errors.Is(err, ErrNotFound) {
						return fmt.Errorf("check %q (id=%d) not found: nothing to update", name, checkID)
					}
					return fmt.Errorf("looking up check %q (id=%d): %w", name, checkID, err)
				}
			}

			// Fetch probe info for validation and offline probe warning.
			probeIDMap, probeOnlineMap, err := FetchProbeInfo(ctx, loader)
			if err != nil {
				return err
			}

			// Client-side validation before hitting the API.
			if errs := ValidateCheckSpec(spec, probeIDMap); len(errs) > 0 {
				return fmt.Errorf("check validation failed:\n  - %s", strings.Join(errs, "\n  - "))
			}

			// Warn if all probes are offline. Advisory diagnostics go to
			// stderr — stdout is reserved for the result document.
			if AllProbesOffline(spec.Probes, probeOnlineMap) {
				cmdio.Warning(cmd.ErrOrStderr(), "all probes for check %q are offline — results will report NODATA", spec.Job)
			}

			// Optional HTTP target pre-flight.
			if opts.ValidateTargets {
				if err := ValidateHTTPTarget(ctx, spec.Settings.CheckType(), spec.Target, 5*time.Second); err != nil {
					cmdio.Warning(cmd.ErrOrStderr(), "target validation: %v", err)
				}
			}

			if opts.DryRun {
				if err := validateRemote(ctx, dryRunClient, cmd.ErrOrStderr(), spec, checkID); err != nil {
					return err
				}
				return opts.IO.Encode(cmd.OutOrStdout(), checkUpdateResult{
					Type:          "gcx.synth.check_update",
					SchemaVersion: "1",
					Action:        actionValidated,
					Job:           spec.Job,
					ID:            checkID,
					Name:          name,
				})
			}

			crud, namespace, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			cr := checkResource{
				CheckSpec: *spec,
				name:      name,
				checkID:   checkID,
			}
			typedObj := &adapter.TypedObject[checkResource]{Spec: cr}
			typedObj.SetName(name)
			typedObj.SetNamespace(namespace)

			// Query the previous status before the update so it reflects the
			// pre-update alertSensitivity threshold.
			var prevStatus string
			if opts.ShowStatus {
				prevSensitivity := existingSensitivity(ctx, loader, checkID, spec.AlertSensitivity)
				prevInfo, err := queryCheckStatus(ctx, loader, spec.Job, spec.Target, prevSensitivity)
				if err != nil {
					cmdio.Warning(cmd.ErrOrStderr(), "could not retrieve previous status: %v", err)
				}
				prevStatus = prevInfo.Status
			}

			if _, err := crud.Update(ctx, name, typedObj); err != nil {
				return fmt.Errorf("updating check %d: %w", checkID, err)
			}

			result := checkUpdateResult{
				Type:           "gcx.synth.check_update",
				SchemaVersion:  "1",
				Action:         "updated",
				Job:            spec.Job,
				ID:             checkID,
				Name:           name,
				PreviousStatus: prevStatus,
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// newSMClient builds an SM checks client from the loader's proxy config.
func newSMClient(ctx context.Context, loader smcfg.Loader) (*Client, error) {
	restCfg, uid, _, err := loader.LoadSMProxyConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to load SM config: %w", err)
	}
	client, err := NewClient(restCfg, uid, loader)
	if err != nil {
		return nil, fmt.Errorf("failed to create SM checks client: %w", err)
	}
	return client, nil
}

// validateRemote asks the SM API to validate spec — as a new check when id is
// 0, otherwise as an update of check id — without persisting anything. Findings
// of any severity other than error are advisory and go to stderr; error
// findings are returned.
func validateRemote(ctx context.Context, client *Client, stderr io.Writer, spec *CheckSpec, id int64) error {
	result, err := client.Validate(ctx, *spec, id)
	if err != nil {
		return fmt.Errorf("validating check %q: %w", spec.Job, err)
	}

	for _, f := range result.Findings {
		if f.Severity != SeverityError {
			cmdio.Warning(stderr, "%s", f)
		}
	}

	if err := result.Error(); err != nil {
		return fmt.Errorf("check %q failed validation:\n%w", spec.Job, err)
	}
	return nil
}

// existingSensitivity fetches the current alertSensitivity for a check so that
// "previous status" is evaluated against the old threshold, not the new spec's.
// Falls back to fallback if the fetch fails for any reason.
func existingSensitivity(ctx context.Context, loader smcfg.Loader, checkID int64, fallback string) string {
	client, err := newSMClient(ctx, loader)
	if err != nil {
		return fallback
	}
	existing, err := client.Get(ctx, checkID)
	if err != nil {
		return fallback
	}
	return existing.AlertSensitivity
}

// ---------------------------------------------------------------------------
// test
// ---------------------------------------------------------------------------

// adHocPollBuffer is added on top of the check's own timeout to account for
// probe scheduling and Loki ingestion delay, matching the Synthetic
// Monitoring app's DEFAULT_TIMEOUT_IN_SECONDS.
const adHocPollBuffer = 30 * time.Second

type testOpts struct {
	IO                cmdio.Options
	File              string
	LogsDatasourceUID string
}

func (o *testOpts) setup(flags *pflag.FlagSet) {
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the check manifest (YAML)")
	flags.StringVar(&o.LogsDatasourceUID, "logs-datasource-uid", "", "UID of the Loki datasource to poll for ad-hoc results")
	o.IO.RegisterCustomCodec("text", &checkTestCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// Validate requires exactly one check source: a saved check NAME or --filename.
// Source mistakes are usage errors (exit 2), matching cobra's own argument
// errors on this command.
func (o *testOpts) Validate(cmd *cobra.Command, args []string) error {
	switch {
	case len(args) > 0 && o.File != "":
		return gcxerrors.NewCommandUsageError(cmd, "NAME and --filename/-f are mutually exclusive", nil)
	case len(args) == 0 && o.File == "":
		return gcxerrors.NewCommandUsageError(cmd, "a saved check NAME or --filename/-f is required", nil)
	}
	return o.IO.Validate()
}

// loadTestSpec returns the check to run: the manifest in file, or, when file is
// empty, the saved check called name (a resource name or numeric ID).
func loadTestSpec(ctx context.Context, loader smcfg.Loader, file, name string) (*CheckSpec, error) {
	if file != "" {
		return readCheckSpec(file)
	}

	if id, ok := extractIDFromSlug(name); !ok || id == 0 {
		return nil, fmt.Errorf("invalid check name %q: must be a resource name (e.g. grafana-instance-health-5594) or numeric ID", name)
	}

	crud, _, err := NewTypedCRUD(ctx, loader)
	if err != nil {
		return nil, err
	}
	typedObj, err := crud.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	return &typedObj.Spec.CheckSpec, nil
}

// checkTestResult is the finite result document for `checks test`.
type checkTestResult struct {
	Type          string             `json:"type" yaml:"type"`
	SchemaVersion string             `json:"schema_version" yaml:"schema_version"`
	Job           string             `json:"job" yaml:"job"`
	Target        string             `json:"target" yaml:"target"`
	AdHocID       string             `json:"adhoc_id" yaml:"adhoc_id"`
	Probes        []AdHocProbeResult `json:"probes" yaml:"probes"`
}

// checkTestCodec is the human "text" codec for checkTestResult values: one
// row per probe plus a summary line.
type checkTestCodec struct{}

func (c *checkTestCodec) Format() format.Format { return "text" }

func (c *checkTestCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *checkTestCodec) Encode(w io.Writer, v any) error {
	r, ok := v.(checkTestResult)
	if !ok {
		return errors.New("invalid data type for check test codec: expected checkTestResult")
	}

	t := style.NewTable("PROBE", "STATUS", "LOGS")
	var succeeded, failed, timedOut int
	for _, p := range r.Probes {
		t.Row(p.ProbeName, string(p.Status), strconv.Itoa(p.LogCount))
		switch p.Status {
		case AdHocSuccess:
			succeeded++
		case AdHocFailure:
			failed++
		case AdHocTimeout:
			timedOut++
		}
	}
	if err := t.Render(w); err != nil {
		return err
	}

	cmdio.Info(w, "Ran ad-hoc check %q against %d probe(s): %d succeeded, %d failed, %d timed out",
		r.Job, len(r.Probes), succeeded, failed, timedOut)
	return nil
}

func newTestCommand(loader smcfg.AdHocLoader) *cobra.Command {
	opts := &testOpts{}
	cmd := &cobra.Command{
		Use:   "test [NAME]",
		Short: "Run a Synthetic Monitoring check once, without saving it.",
		Long: `Run a Synthetic Monitoring check once against its probes without persisting
it — the check is never saved or modified, and no schedule is created.

The check comes from either a saved check, named by NAME, or a YAML manifest
passed with --filename. Exactly one of the two is required.

Results are recovered by polling Loki for the log lines the probes emit for
this execution (tagged type="adhoc"), the same mechanism the Synthetic
Monitoring app's "Test" button uses. Requires a Loki datasource containing SM
ad-hoc logs, and read access to it.

Note: ad-hoc test executions are billed the same as scheduled check
executions. See ` + docs.SyntheticMonitoringInvoice + `.`,
		Example: `  # Run a saved check once (resource name from 'checks list', or numeric ID).
  gcx synthetic-monitoring checks test grafana-instance-health-5594
  gcx synthetic-monitoring checks test 5594

  # Run a check once from a YAML file.
  gcx synthetic-monitoring checks test -f check.yaml

  # Specify the Loki datasource to poll for results.
  gcx synthetic-monitoring checks test 5594 --logs-datasource-uid my-loki`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(cmd, args); err != nil {
				return err
			}

			ctx := cmd.Context()

			probeIDMap, _, err := FetchProbeInfo(ctx, loader)
			if err != nil {
				return err
			}

			var name string
			if len(args) > 0 {
				name = args[0]
			}
			spec, err := loadTestSpec(ctx, loader, opts.File, name)
			if err != nil {
				return err
			}

			if errs := ValidateCheckSpec(spec, probeIDMap); len(errs) > 0 {
				return fmt.Errorf("check validation failed:\n  - %s", strings.Join(errs, "\n  - "))
			}

			probeIDs, err := resolveProbeIDs(spec.Probes, probeIDMap)
			if err != nil {
				return fmt.Errorf("resolving probes for %q: %w", spec.Job, err)
			}
			probeNames := make(map[int64]string, len(probeIDs))
			for i, id := range probeIDs {
				probeNames[id] = spec.Probes[i]
			}

			smRestCfg, smDSUID, _, err := loader.LoadSMProxyConfig(ctx)
			if err != nil {
				return err
			}
			client, err := NewClient(smRestCfg, smDSUID, loader)
			if err != nil {
				return err
			}

			resp, err := client.RunAdhoc(ctx, AdHocCheckRequest{
				Timeout:  spec.Timeout,
				Settings: spec.Settings,
				Probes:   probeIDs,
				Target:   spec.Target,
			})
			if err != nil {
				return fmt.Errorf("running ad-hoc check %q: %w", spec.Job, err)
			}

			dsUID, err := resolveLogsDataSourceUID(ctx, opts.LogsDatasourceUID, loader)
			if err != nil {
				return err
			}
			grafanaRestCfg, err := loader.LoadGrafanaConfig(ctx)
			if err != nil {
				return err
			}
			lokiClient, err := loki.NewClient(grafanaRestCfg)
			if err != nil {
				return err
			}

			pollTimeout := adHocPollBuffer + time.Duration(spec.Timeout)*time.Millisecond
			probeResults, err := PollAdHocResults(ctx, lokiClient, dsUID, resp.ID, probeNames, pollTimeout)
			if err != nil {
				return fmt.Errorf("polling ad-hoc results for %q: %w", spec.Job, err)
			}

			result := checkTestResult{
				Type:          "gcx.synth.check_test",
				SchemaVersion: "1",
				Job:           spec.Job,
				Target:        spec.Target,
				AdHocID:       resp.ID,
				Probes:        probeResults,
			}
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// delete
// ---------------------------------------------------------------------------

type deleteOpts struct {
	IO    cmdio.Options
	Force bool
}

func (o *deleteOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.Force, "force", false, "Skip confirmation prompt")
	// The delete result flows through the codec system: the default text
	// codec reproduces the historical per-target lines byte-for-byte; agent
	// mode and explicit -o json/yaml get the structured document.
	o.IO.RegisterCustomCodec("text", &deleteResultCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

// deleteBatchResult is the finite result document for `checks delete` (and
// its mirror in the probes package). Bespoke rather than a
// cmdio.BatchMutation because the historical human output enumerates each
// deleted target, so the result must carry them.
type deleteBatchResult struct {
	Type          string                  `json:"type" yaml:"type"`
	SchemaVersion string                  `json:"schema_version" yaml:"schema_version"`
	Action        string                  `json:"action" yaml:"action"`
	Summary       cmdio.MutationSummary   `json:"summary" yaml:"summary"`
	Deleted       []string                `json:"deleted" yaml:"deleted"`
	Failures      []cmdio.MutationFailure `json:"failures" yaml:"failures"`
}

func newDeleteBatchResult() deleteBatchResult {
	return deleteBatchResult{
		Type:          "gcx.synth.delete_batch",
		SchemaVersion: "1",
		Action:        "deleted",
		Deleted:       []string{},
		Failures:      []cmdio.MutationFailure{},
	}
}

// deleteResultCodec is the human "text" codec for deleteBatchResult values:
// exactly the per-target lines delete has always printed. Failures stay on
// stderr as diagnostics, matching the pre-codec behavior.
type deleteResultCodec struct{}

func (c *deleteResultCodec) Format() format.Format { return "text" }

func (c *deleteResultCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *deleteResultCodec) Encode(w io.Writer, v any) error {
	result, ok := v.(deleteBatchResult)
	if !ok {
		return errors.New("invalid data type for delete result codec: expected deleteBatchResult")
	}
	for _, name := range result.Deleted {
		cmdio.Success(w, "Deleted check %s", name)
	}
	return nil
}

// emitPartialResult writes the completed result document (which enumerates
// the failure) to stdout and returns the exit-4 sentinel. Call only after at
// least one target succeeded — the cause additionally goes to stderr because
// reportError writes nothing more for an EmittedError.
func emitPartialResult(cmd *cobra.Command, io *cmdio.Options, result any, cause error) error {
	cmdio.Error(cmd.ErrOrStderr(), "%v", cause)
	if err := io.Encode(cmd.OutOrStdout(), result); err != nil {
		return err
	}
	return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, cause)
}

func newDeleteCommand(loader smcfg.Loader) *cobra.Command {
	opts := &deleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete NAME...",
		Short: "Delete Synthetic Monitoring checks.",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}

			ctx := cmd.Context()

			// The prompt and the decline note are diagnostics — stderr keeps
			// them out of the stdout result document.
			proceed, err := providers.ConfirmDestructive(cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
				fmt.Sprintf("Delete %d check(s)?", len(args)))
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}

			crud, _, err := NewTypedCRUD(ctx, loader)
			if err != nil {
				return err
			}

			result := newDeleteBatchResult()
			for i, name := range args {
				// Accepts both slug-id names (grafana-instance-health-5594) and bare numeric IDs (5594).
				// DeleteFn extracts the numeric ID via extractIDFromSlug.
				if err := crud.Delete(ctx, name); err != nil {
					cause := fmt.Errorf("deleting check %s: %w", name, err)
					result.Summary.Failed++
					result.Summary.Skipped = len(args) - i - 1
					result.Failures = append(result.Failures, cmdio.MutationFailure{
						Target: cmdio.MutationTarget{Kind: "Check", Name: name},
						Error:  cause.Error(),
					})
					if result.Summary.Succeeded == 0 {
						return cause
					}
					return emitPartialResult(cmd, &opts.IO, result, cause)
				}
				result.Deleted = append(result.Deleted, name)
				result.Summary.Succeeded++
			}

			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

// encodeGetTable renders a single check as a table row, appending SUCCESS and STATUS
// columns when status info is available (non-empty Status).
func encodeGetTable(w io.Writer, c Check, info checkStatusInfo, wide bool) error {
	headers := []string{"NAME", "JOB", "TARGET", "TYPE"}
	row := []string{checkDisplayName(c), c.Job, c.Target, c.Settings.CheckType()}

	if wide {
		headers = append(headers, "ENABLED", "FREQ", "TIMEOUT", "PROBES")
		row = append(row,
			strconv.FormatBool(c.Enabled),
			fmt.Sprintf("%ds", c.Frequency/1000),
			fmt.Sprintf("%ds", c.Timeout/1000),
			strconv.Itoa(len(c.Probes)))
	}

	if info.Status != "" {
		successStr := "--"
		if info.Success != nil {
			successStr = fmt.Sprintf("%.2f%%", *info.Success*100)
		}
		headers = append(headers, "SUCCESS", "STATUS")
		row = append(row, successStr, info.Status)
	}

	t := style.NewTable(headers...)
	t.Row(row...)

	return t.Render(w)
}

// checkDisplayName computes the user-facing "slug-id" resource name from a Check.
// This is the name the user passes to get, update, and delete commands.
func checkDisplayName(c Check) string {
	name := slugifyJob(c.Job)
	if c.ID != 0 {
		name += "-" + strconv.FormatInt(c.ID, 10)
	}
	return name
}

// loadCheckSpec reads the manifest at file and, when scriptPath is set,
// replaces the check's script with the contents of that JavaScript file
// (base64-encoded for the API). It makes no API calls, so callers run it
// before any request. A --script that cannot be applied is a usage error.
func loadCheckSpec(cmd *cobra.Command, file, scriptPath string) (*CheckSpec, error) {
	var script []byte
	if scriptPath != "" {
		var err error
		script, err = os.ReadFile(scriptPath)
		if err != nil {
			return nil, gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--script: reading %s: %v", scriptPath, err), err)
		}
		if strings.TrimSpace(string(script)) == "" {
			return nil, gcxerrors.NewCommandUsageError(cmd, fmt.Sprintf("--script: %s is empty", scriptPath), nil)
		}
	}

	spec, err := readCheckSpec(file)
	if err != nil {
		return nil, err
	}

	if scriptPath != "" {
		checkType := spec.Settings.CheckType()
		if !scriptCheckTypes[checkType] {
			return nil, gcxerrors.NewCommandUsageError(cmd,
				fmt.Sprintf("--script is only supported for scripted and browser checks; %s declares a %q check", file, checkType), nil)
		}
		nested, _ := spec.Settings[checkType].(map[string]any)
		spec.Settings = withScript(spec.Settings, checkType, nested, base64.StdEncoding.EncodeToString(script))
	}
	return spec, nil
}

// readCheckSpec reads and parses a single-document check YAML file into a CheckSpec.
// Returns an error if the file contains multiple YAML documents (use "gcx resources push" for batch).
func readCheckSpec(filePath string) (*CheckSpec, error) {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", filePath, err)
	}

	// Reject multi-document YAML — create/update operate on a single check.
	if hasMultipleDocuments(data) {
		return nil, fmt.Errorf("%s contains multiple YAML documents — create/update operate on a single check; use 'gcx resources push checks.syntheticmonitoring' for batch operations", filePath)
	}

	var obj unstructured.Unstructured
	if err := format.NewYAMLCodec().Decode(strings.NewReader(string(data)), &obj); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", filePath, err)
	}

	res, err := resources.FromUnstructured(&obj)
	if err != nil {
		return nil, fmt.Errorf("building resource from %s: %w", filePath, err)
	}

	spec, _, err := FromResource(res)
	if err != nil {
		return nil, fmt.Errorf("converting resource from %s: %w", filePath, err)
	}

	// A scripted/browser check's script may have been left as plaintext by
	// 'checks get --decode-script' (or written by hand); re-encode it to the
	// base64 the API expects. A no-op if it's already base64.
	spec.Settings = encodeScriptSettings(spec.Settings)

	return spec, nil
}

// decodeScriptInSpec decodes a scripted/browser check's base64 script to
// plaintext in place, on the unstructured spec.settings produced by
// marshaling a checkResource/CheckSpec. No-op if spec.settings is missing,
// malformed, or not a scripted/browser check.
func decodeScriptInSpec(obj *unstructured.Unstructured) {
	spec, ok := obj.Object["spec"].(map[string]any)
	if !ok {
		return
	}
	settingsRaw, ok := spec["settings"].(map[string]any)
	if !ok {
		return
	}
	if decoded, changed := decodeScriptSettings(CheckSettings(settingsRaw)); changed {
		spec["settings"] = map[string]any(decoded)
	}
}

// hasMultipleDocuments checks if YAML data contains more than one document
// by looking for "---" document separators on their own line.
func hasMultipleDocuments(data []byte) bool {
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) == "---" {
			return true
		}
	}
	return false
}

// updateNameInFile rewrites metadata.name in a YAML file to newName.
// This is used after a create to persist the server-assigned resource name.
func updateNameInFile(filePath, newName string) error {
	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}

	lines := strings.Split(string(data), "\n")
	inMetadata := false
	// childIndent is the indentation of the keys directly under metadata. Only
	// a name at that depth is metadata.name; deeper ones belong to labels,
	// annotations and the like.
	childIndent := -1
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "metadata:" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			inMetadata = true
			continue
		}
		if inMetadata {
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			// Stop searching if we leave the metadata block (new top-level key).
			if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
				break
			}
			indent := len(line) - len(strings.TrimLeft(line, " \t"))
			if childIndent < 0 {
				childIndent = indent
			}
			if indent == childIndent && strings.HasPrefix(trimmed, "name:") {
				lines[i] = strings.Replace(line, trimmed, "name: "+strconv.Quote(newName), 1)
				break
			}
		}
	}

	return os.WriteFile(filePath, []byte(strings.Join(lines, "\n")), 0600)
}
