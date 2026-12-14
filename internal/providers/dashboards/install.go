package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/grafanameta"
	"github.com/grafana/gcx/internal/httputils"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

const (
	dashboardGroup = "dashboard.grafana.app"
	// installAPIVersion is the API version install writes with by default:
	// grafana.com dashboards and exported dashboard JSON are the classic
	// dashboard model, which the v0 and v1 dashboard APIs serve.
	installAPIVersion = dashboardGroup + "/v1beta1"

	// grafanaComIDField is the dashboard JSON field that holds the grafana.com
	// catalog ID a dashboard was installed from. The name is Grafana's own,
	// from grafana.net, grafana.com's old name: Grafana's Import page sets it
	// too, so it can't change.
	grafanaComIDField = "gnetId"

	// annoKeyMessage is the version message Grafana shows in a dashboard's
	// history.
	annoKeyMessage = "grafana.app/message"

	// expressionDatasource is the datasource of Grafana's server-side
	// expressions. Grafana's Import always fills inputs of this type with it.
	expressionDatasource = "__expr__"
)

// Install actions.
const (
	installCreated   = "created"
	installUpdated   = "updated"
	installUnchanged = "unchanged"
)

// installDeps holds what install reaches the outside world with. Tests
// replace them.
type installDeps struct {
	binding native.Binding
	// grafanaComURL replaces https://grafana.com, for tests.
	grafanaComURL string
	stdin         io.Reader
}

type installOpts struct {
	IO         cmdio.Options
	APIVersion string
	// GrafanaCom and Filename are the two sources: exactly one is set.
	GrafanaCom int
	Filename   string
	Revision   int
	Datasource string
	Inputs     []string
	UID        string
	Folder     string
	Force      bool
	// IncludeManaged lets install replace a dashboard that another tool
	// manages, as for 'gcx resources push'.
	IncludeManaged bool
	// uidSet is whether --uid was passed, so an empty one is an error rather
	// than the dashboard's own UID.
	uidSet bool
}

func (o *installOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &installTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)

	flags.IntVar(&o.GrafanaCom, "grafana-com", 0, "ID of the grafana.com dashboard to install, as its catalog page's \"Copy ID to clipboard\" copies it")
	flags.StringVarP(&o.Filename, "filename", "f", "", "Dashboard JSON or YAML file to install ('-' reads stdin)")
	flags.IntVar(&o.Revision, "revision", 0, "With --grafana-com, the revision to install (default: the latest)")
	flags.StringVar(&o.Datasource, "datasource", "", "UID of the datasource for the dashboard's datasource inputs, or the default of its datasource variables, when they're all of one type")
	flags.StringArrayVar(&o.Inputs, "input", nil, "Value of a dashboard input, as NAME=VALUE (repeatable), such as DS_PROMETHEUS=<datasource UID>")
	flags.StringVar(&o.UID, "uid", "", "UID to install the dashboard as, such as for a copy (default: the dashboard's own UID)")
	flags.StringVar(&o.Folder, "folder", "", "UID of the folder to install the dashboard into, moving it if it's elsewhere (default: its current folder, or the root folder for a new one)")
	flags.BoolVar(&o.Force, "force", false, "Replace the installed dashboard without asking, even when it's the same revision; changes made to it in Grafana are lost. GCX_AUTO_APPROVE=true only answers the question")
	flags.BoolVar(&o.IncludeManaged, "include-managed", false, "Also replace a dashboard that another tool, such as Terraform or Git Sync, manages; that tool may reject or revert the change")
	flags.StringVar(&o.APIVersion, "api-version", installAPIVersion, "Version of the classic dashboard API to write with, such as v1beta1 or v1")
}

func (o *installOpts) Validate() error {
	switch {
	case o.GrafanaCom == 0 && o.Filename == "":
		return errors.New("--grafana-com <id> or --filename / -f <file> is required")
	case o.GrafanaCom != 0 && o.Filename != "":
		return errors.New("--grafana-com and --filename / -f can't be combined: install one dashboard at a time")
	case o.GrafanaCom < 0:
		return fmt.Errorf("--grafana-com must be a grafana.com dashboard ID, got %d", o.GrafanaCom)
	case o.Revision < 0:
		return fmt.Errorf("--revision must be a positive revision number, got %d", o.Revision)
	case o.Revision != 0 && o.GrafanaCom == 0:
		return errors.New("--revision only applies with --grafana-com: a file is installed as it is")
	}
	if o.uidSet && strings.TrimSpace(o.UID) == "" {
		return errors.New("--uid is empty: pass the UID to install the dashboard as, or leave out --uid to use its own")
	}
	for _, in := range o.Inputs {
		name, value, ok := strings.Cut(in, "=")
		if !ok || name == "" {
			return fmt.Errorf("--input %q must be NAME=VALUE", in)
		}
		// As on Grafana's Import page, every input needs a value.
		if value == "" {
			return fmt.Errorf("--input %q has no value after the =", in)
		}
	}
	version, err := native.ParseAPIVersion(dashboardGroup, o.APIVersion)
	if err != nil {
		return err
	}
	if !isClassicVersion(version) {
		return fmt.Errorf("--api-version %q isn't a version of the classic dashboard model, which install writes: use %s, or create a v2 dashboard with 'gcx dashboards create -f'",
			o.APIVersion, installAPIVersion)
	}
	return o.IO.Validate()
}

// isClassicVersion reports whether a dashboard API version serves the
// classic dashboard model rather than v2's.
func isClassicVersion(version string) bool {
	return strings.HasPrefix(version, "v0") || strings.HasPrefix(version, "v1")
}

// inputValues returns the --input values by name.
func (o *installOpts) inputValues() map[string]string {
	values := make(map[string]string, len(o.Inputs))
	for _, in := range o.Inputs {
		name, value, _ := strings.Cut(in, "=")
		values[name] = value
	}
	return values
}

// installSource says where an installed dashboard came from.
type installSource struct {
	// Kind is "grafana.com" or "file".
	Kind string `json:"kind" yaml:"kind"`
	// ID and Revision identify a grafana.com dashboard.
	ID       int `json:"id,omitempty" yaml:"id,omitempty"`
	Revision int `json:"revision,omitempty" yaml:"revision,omitempty"`
	// Path is the file read, or "-" for stdin.
	Path string `json:"path,omitempty" yaml:"path,omitempty"`
}

func (s installSource) String() string {
	if s.Kind == "file" {
		if s.Path == "-" {
			return "stdin"
		}
		return s.Path
	}
	return fmt.Sprintf("grafana.com dashboard %d", s.ID)
}

// flag is the install flag that selects the source, for suggested commands.
func (s installSource) flag() string {
	if s.Kind == "file" {
		return "-f " + s.Path
	}
	return fmt.Sprintf("--grafana-com %d", s.ID)
}

// installResult is the result document of `dashboards install`: the shared
// single-mutation shape, with what was installed.
type installResult struct {
	cmdio.SingleMutation `yaml:",inline"`

	Title string `json:"title,omitempty" yaml:"title,omitempty"`
	// Revision is the installed dashboard's revision, and PreviousRevision
	// the one it replaced. 0 means the dashboard has none.
	Revision         int           `json:"revision" yaml:"revision"`
	PreviousRevision *int          `json:"previous_revision,omitempty" yaml:"previous_revision,omitempty"`
	Source           installSource `json:"source" yaml:"source"`
	URL              string        `json:"url,omitempty" yaml:"url,omitempty"`
}

// installTextCodec renders the install result for people.
type installTextCodec struct{}

func (c *installTextCodec) Format() format.Format { return "text" }

func (c *installTextCodec) Decode(io.Reader, any) error {
	return errors.New("text codec does not support decoding")
}

func (c *installTextCodec) Encode(w io.Writer, value any) error {
	r, ok := value.(installResult)
	if !ok {
		return errors.New("invalid data type for install text codec: expected installResult")
	}
	switch r.Action {
	case installCreated:
		cmdio.Success(w, "dashboard %q created from %s, %s", r.Target.Name, r.Source, revisionText(r.Revision))
	case installUpdated:
		was := ""
		if r.PreviousRevision != nil && *r.PreviousRevision > 0 {
			was = fmt.Sprintf(" (was %d)", *r.PreviousRevision)
		}
		switch {
		case r.Revision > 0 && r.PreviousRevision != nil && *r.PreviousRevision == r.Revision:
			cmdio.Success(w, "dashboard %q installed again from %s, revision %d", r.Target.Name, r.Source, r.Revision)
		case r.Revision > 0:
			cmdio.Success(w, "dashboard %q updated from %s to revision %d%s", r.Target.Name, r.Source, r.Revision, was)
		default:
			cmdio.Success(w, "dashboard %q updated from %s, no revision", r.Target.Name, r.Source)
		}
	default:
		cmdio.Success(w, "dashboard %q already has %s: nothing installed. To install it again, for example with another --datasource, pass --force",
			r.Target.Name, revisionText(r.Revision))
	}
	if r.URL != "" {
		fmt.Fprintf(w, "  %s\n", r.URL)
	}
	return nil
}

func revisionText(revision int) string {
	if revision > 0 {
		return fmt.Sprintf("revision %d", revision)
	}
	return "no revision"
}

// installError is an install failure that names what to do next.
func installError(exitCode int, summary, details string, suggestions ...string) error {
	return &gcxerrors.DetailedError{Summary: summary, Details: details, Suggestions: suggestions, ExitCode: &exitCode}
}

func newInstallCommand(loader GrafanaConfigLoader) *cobra.Command {
	return newInstallCommandWithDeps(&installDeps{
		binding: native.Bind(loader, native.Config{Group: dashboardGroup, Resource: "dashboards"}),
	})
}

func newInstallCommandWithDeps(deps *installDeps) *cobra.Command {
	opts := &installOpts{}
	cmd := &cobra.Command{
		Use:   "install (--grafana-com <id> | -f <file>)",
		Short: "Install a dashboard from grafana.com or a dashboard file.",
		Long: `Install a dashboard from the grafana.com catalog (--grafana-com) or a
dashboard JSON or YAML file (-f), filling in its inputs, such as its
datasource, the way Grafana's Import page does. Installing again updates the
dashboard in place when the source is a newer revision of it, and does nothing
for the same revision unless you pass --force. Replacing a newer revision, a
dashboard from another source, or one without a revision, which saving it in
Grafana leaves, asks for confirmation, which --force or GCX_AUTO_APPROVE=true
skips; replacing one that another tool, such as Terraform or Git Sync,
manages needs --include-managed. There is no --dry-run.`,
		Example: `  # Install the latest revision of a grafana.com dashboard
  gcx dashboards install --grafana-com 19665 --datasource <prometheus-uid>

  # Install a given revision
  gcx dashboards install --grafana-com 19665 --revision 2 --datasource <prometheus-uid>

  # Install a dashboard JSON file into a folder
  gcx dashboards install -f ./k6-runs.json --folder <folder-uid>

  # Fill each input of a dashboard that reads datasources of different types
  gcx dashboards install --grafana-com 14055 --input DS_PROMETHEUS=<prometheus-uid> --input DS_LOKI=<loki-uid>

  # Install again even if the stack already has this revision
  gcx dashboards install --grafana-com 19665 --datasource <prometheus-uid> --force -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.uidSet = cmd.Flags().Changed("uid")
			if err := opts.Validate(); err != nil {
				return gcxerrors.NewCommandUsageError(cmd, "", err)
			}
			ctx := cmd.Context()
			stdin := deps.stdin
			if stdin == nil {
				stdin = cmd.InOrStdin()
			}
			data, source, err := loadInstallSource(ctx, newGrafanaComClient(ctx, deps.grafanaComURL), opts, stdin)
			if err != nil {
				return err
			}
			// Check the dashboard and its inputs before contacting Grafana.
			prepared, err := prepareInstall(data, source, opts)
			if err != nil {
				return err
			}
			access, err := deps.binding.Load(ctx, native.LoadOptions{APIVersion: opts.APIVersion})
			if err != nil {
				return err
			}
			if err := checkLibraryPanels(ctx, access.Config, prepared, source); err != nil {
				return err
			}
			run := installRun{force: opts.Force, includeManaged: opts.IncludeManaged, in: cmd.InOrStdin(), out: cmd.ErrOrStderr()}
			result, err := install(ctx, access.Client, access.Descriptor, prepared, source, run)
			if err != nil {
				return err
			}
			result.URL = dashboardURLFromParts(access.Config.GrafanaURL, result.Target.Name, "")
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// loadInstallSource reads the dashboard from grafana.com (--grafana-com) or a
// file (--filename).
func loadInstallSource(ctx context.Context, gc *grafanaComClient, opts *installOpts, stdin io.Reader) ([]byte, installSource, error) {
	if opts.GrafanaCom > 0 {
		data, revision, err := gc.fetch(ctx, opts.GrafanaCom, opts.Revision)
		if err != nil {
			return nil, installSource{}, err
		}
		return data, installSource{Kind: "grafana.com", ID: opts.GrafanaCom, Revision: revision}, nil
	}
	source := installSource{Kind: "file", Path: opts.Filename}
	reader := stdin
	if opts.Filename != "-" {
		f, err := os.Open(opts.Filename)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, source, installError(gcxerrors.ExitUsageError, "Dashboard file not found",
				opts.Filename+" doesn't exist.",
				"Check the path of the dashboard file",
				"Install a grafana.com dashboard instead: gcx dashboards install --grafana-com <id>")
		}
		if err != nil {
			return nil, source, fmt.Errorf("could not open %s: %w", opts.Filename, err)
		}
		defer f.Close()
		reader = f
	}
	data, err := httputils.ReadResponseBody(reader, maxDashboardBytes)
	if err != nil {
		return nil, source, fmt.Errorf("could not read %s: %w", source, err)
	}
	return data, source, nil
}

// preparedDashboard is a dashboard ready to install, with its inputs filled
// in. The API version it's written with comes from discovery, later.
type preparedDashboard struct {
	UID   string
	Title string
	Spec  map[string]any
	// Folder is the folder to install into, from --folder.
	Folder string
	// Revision is the dashboard's revision, 0 when it has none.
	Revision int
	// CatalogID is the dashboard's grafana.com ID, 0 when it's not from
	// grafana.com.
	CatalogID     int
	LibraryPanels []libraryPanelRef
}

// libraryPanelRef is a library panel a dashboard uses.
type libraryPanelRef struct {
	UID  string
	Name string
}

func (l libraryPanelRef) String() string {
	if l.Name == "" {
		return l.UID
	}
	return fmt.Sprintf("%q (%s)", l.Name, l.UID)
}

// prepareInstall turns the source's dashboard into the one to install.
func prepareInstall(data []byte, source installSource, opts *installOpts) (*preparedDashboard, error) {
	decoded, err := decodeDashboard(data, source)
	if err != nil {
		return nil, err
	}
	dash, usedDatasource, err := fillInputs(decoded, source, opts)
	if err != nil {
		return nil, err
	}
	p := &preparedDashboard{Folder: opts.Folder, LibraryPanels: libraryPanels(dash)}
	for _, lp := range p.LibraryPanels {
		if !grafanaUID.MatchString(lp.UID) {
			return nil, installError(gcxerrors.ExitGeneralError, "Invalid library panel UID",
				fmt.Sprintf("%s uses library panel %s, whose UID isn't a Grafana UID: "+
					"up to 40 letters, digits, hyphens and underscores.", source, lp),
				"Import the dashboard in Grafana instead: Dashboards > New > Import")
		}
	}
	for _, key := range []string{"__inputs", "__requires", "__elements", "id"} {
		delete(dash, key)
	}

	p.UID = opts.UID
	if p.UID == "" {
		p.UID, _ = dash["uid"].(string)
	}
	if p.UID == "" && source.Kind == "grafana.com" {
		p.UID = fmt.Sprintf("grafana-com-%d", source.ID)
	}
	if p.UID == "" {
		return nil, installError(gcxerrors.ExitUsageError, "Dashboard UID required",
			source.String()+" has no uid.",
			fmt.Sprintf("Name it: gcx dashboards install %s --uid <uid>", source.flag()))
	}
	dash["uid"] = p.UID

	if source.Kind == "grafana.com" {
		dash[grafanaComIDField] = source.ID
		dash["revision"] = source.Revision
		p.CatalogID, p.Revision = source.ID, source.Revision
	} else {
		p.CatalogID, _ = wholeNumber(dash[grafanaComIDField])
		if raw := dash["revision"]; raw != nil {
			revision, ok := wholeNumber(raw)
			if !ok || revision < 0 {
				return nil, installError(gcxerrors.ExitUsageError, "Invalid dashboard revision",
					fmt.Sprintf("the revision of %s must be a positive whole number, got %v.", source, raw),
					"Fix the dashboard's \"revision\" field, or remove it")
			}
			p.Revision = revision
		}
	}

	if opts.Datasource != "" && !usedDatasource {
		found, err := setDatasourceVariables(dash, opts.Datasource, source)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, installError(gcxerrors.ExitUsageError, "--datasource has nothing to set",
				source.String()+" has no datasource input or datasource variable for --datasource to set.",
				"Install it without --datasource: gcx dashboards install "+source.flag())
		}
	}
	p.Title, _ = dash["title"].(string)
	p.Spec = dash
	return p, nil
}

// decodeDashboard reads a classic dashboard, in JSON or YAML. It refuses
// Kubernetes manifests, which 'gcx dashboards create' and 'gcx resources
// push' take.
func decodeDashboard(data []byte, source installSource) (map[string]any, error) {
	var raw map[string]any
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("%s is empty", source)
	}
	if trimmed[0] == '{' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%s isn't valid dashboard JSON: %w", source, err)
		}
	} else if err := format.NewYAMLCodec().Decode(bytes.NewReader(data), &raw); err != nil {
		return nil, fmt.Errorf("%s is neither dashboard JSON nor YAML: %w", source, err)
	}
	if raw == nil {
		return nil, fmt.Errorf("%s is empty", source)
	}
	if kind, ok := raw["kind"]; ok {
		return nil, manifestError(raw, kind, source)
	}
	if err := checkClassicDashboard(raw, source); err != nil {
		return nil, err
	}
	return raw, nil
}

// manifestError refuses a Kubernetes manifest, and suggests what takes it:
// 'gcx dashboards create' for a Dashboard, at its own API version, and
// 'gcx resources push' for anything else. Only a classic Dashboard's spec is
// a dashboard install takes.
func manifestError(raw map[string]any, kind any, source installSource) error {
	file := source.Path
	if file == "-" {
		file = "<file>"
	}
	details := fmt.Sprintf("%s is a %v manifest, and install takes a plain dashboard in JSON or YAML.", source, kind)
	apiVersion, _ := raw["apiVersion"].(string)
	gv, _ := schema.ParseGroupVersion(apiVersion)
	switch {
	case kind != "Dashboard" || gv.Group != dashboardGroup:
		return installError(gcxerrors.ExitUsageError, "Manifests not supported", details,
			"Push the manifest instead: gcx resources push -p "+file)
	case !isClassicVersion(gv.Version):
		return installError(gcxerrors.ExitUsageError, "Manifests not supported",
			details+" It's also a v2 dashboard, and install writes the classic dashboard model.",
			fmt.Sprintf("Create the dashboard from the manifest: gcx dashboards create -f %s --api-version %s", file, apiVersion))
	}
	return installError(gcxerrors.ExitUsageError, "Manifests not supported", details,
		fmt.Sprintf("Create the dashboard from the manifest: gcx dashboards create -f %s --api-version %s", file, apiVersion),
		"Install the dashboard in its spec field instead: save the spec as a file and pass it to -f")
}

// checkClassicDashboard checks that d is a classic dashboard: it has panels,
// or rows for dashboards from before schema version 16, which Grafana
// migrates.
func checkClassicDashboard(d map[string]any, source installSource) error {
	_, panels := d["panels"]
	_, rows := d["rows"]
	if panels || rows {
		return nil
	}
	if _, ok := d["elements"]; ok {
		return installError(gcxerrors.ExitUsageError, "v2 dashboards not supported",
			source.String()+" is a v2 dashboard, and install writes the classic dashboard model.",
			"Create it from a v2 manifest with: gcx dashboards create -f <manifest> --api-version dashboard.grafana.app/v2")
	}
	return fmt.Errorf("%s isn't a dashboard: it has neither panels nor rows", source)
}

// dashboardInput is an entry of a dashboard's __inputs: a value Grafana's
// Import asks for, which the dashboard references as ${NAME}.
type dashboardInput struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	PluginID string `json:"pluginId"`
	Value    any    `json:"value"`
}

func (in dashboardInput) String() string {
	if in.Type == "datasource" {
		return fmt.Sprintf("%s (a %s datasource)", in.Name, in.PluginID)
	}
	return fmt.Sprintf("%s (a %s input)", in.Name, in.Type)
}

func (in dashboardInput) value() string {
	switch v := in.Value.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

func dashboardInputs(dash map[string]any, source installSource) ([]dashboardInput, error) {
	raw, ok := dash["__inputs"]
	if !ok || raw == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("%s has invalid __inputs: %w", source, err)
	}
	var inputs []dashboardInput
	if err := json.Unmarshal(data, &inputs); err != nil {
		return nil, fmt.Errorf("%s has invalid __inputs: %w", source, err)
	}
	named := inputs[:0]
	for _, in := range inputs {
		if in.Name != "" {
			named = append(named, in)
		}
	}
	return named, nil
}

// grafanaUID matches the UIDs Grafana gives resources: up to 40 letters,
// digits, hyphens and underscores.
var grafanaUID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

// inputReference matches a reference to an input, ${NAME}, as Grafana's
// Import does.
var inputReference = regexp.MustCompile(`\$\{[^}]+\}`)

// fillInputs fills in the dashboard's references to its inputs the way
// Grafana's Import does: in string values only, in one pass, so a value is
// never filled in again. It reports whether --datasource filled any.
func fillInputs(dash map[string]any, source installSource, opts *installOpts) (map[string]any, bool, error) {
	inputs, err := dashboardInputs(dash, source)
	if err != nil {
		return nil, false, err
	}
	given := opts.inputValues()
	known := make(map[string]bool, len(inputs))
	for _, in := range inputs {
		known[in.Name] = true
	}
	for name := range given {
		if !known[name] {
			details := fmt.Sprintf("%s has no input named %s.", source, name)
			if len(inputs) == 0 {
				details += " It has no inputs."
			} else {
				details += " Its inputs are " + joinInputs(inputs) + "."
			}
			return nil, false, installError(gcxerrors.ExitUsageError, "Unknown dashboard input", details,
				"Name one of its inputs: gcx dashboards install "+source.flag()+" --input NAME=VALUE")
		}
	}

	// --datasource is one datasource, so it can only fill inputs that all
	// ask for one type. Expressions are filled in by install.
	var open []dashboardInput
	types := map[string]bool{}
	for _, in := range inputs {
		if _, ok := given[in.Name]; !ok && in.Type == "datasource" && in.PluginID != expressionDatasource {
			open = append(open, in)
			types[in.PluginID] = true
		}
	}
	if opts.Datasource != "" && len(types) > 1 {
		return nil, false, installError(gcxerrors.ExitUsageError, "One datasource per type required",
			fmt.Sprintf("%s reads datasources of different types: %s, so --datasource can't fill them all.", source, joinInputs(open)),
			"Fill each one: gcx dashboards install "+source.flag()+inputFlags(open),
			"List datasources: gcx datasources list")
	}

	values := map[string]string{}
	var missing []dashboardInput
	usedDatasource := false
	for _, in := range inputs {
		if v, ok := given[in.Name]; ok {
			values["${"+in.Name+"}"] = v
			continue
		}
		switch {
		case in.Type == "datasource" && in.PluginID == expressionDatasource:
			values["${"+in.Name+"}"] = expressionDatasource
		case in.Type == "datasource" && opts.Datasource != "":
			values["${"+in.Name+"}"] = opts.Datasource
			usedDatasource = true
		case in.Type == "constant" && in.value() != "":
			values["${"+in.Name+"}"] = in.value()
		default:
			missing = append(missing, in)
		}
	}
	if len(missing) > 0 {
		suggestions := []string{"Fill each one: gcx dashboards install " + source.flag() + inputFlags(missing)}
		if len(types) == 1 {
			suggestions = append([]string{"Use one datasource for all of them: gcx dashboards install " + source.flag() + " --datasource <uid>"}, suggestions...)
		}
		suggestions = append(suggestions, "List datasources: gcx datasources list")
		return nil, false, installError(gcxerrors.ExitUsageError, "Dashboard inputs required",
			fmt.Sprintf("%s needs a value for %s.", source, joinInputs(missing)), suggestions...)
	}
	if len(values) == 0 {
		return dash, false, nil
	}

	// Each filled-in value can make the dashboard bigger: bound how much.
	room := maxDashboardBytes
	tooBig := false
	fill := func(s string) string {
		return inputReference.ReplaceAllStringFunc(s, func(ref string) string {
			value, ok := values[ref]
			if !ok || tooBig {
				return ref
			}
			if room -= len(value) - len(ref); room < 0 {
				tooBig = true
				return ref
			}
			return value
		})
	}
	filled, ok := mapStrings(dash, fill).(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("%s: filling in its inputs failed", source)
	}
	if tooBig {
		return nil, false, fmt.Errorf("%s: filling in its inputs makes it bigger than %d MiB", source, maxDashboardBytes>>20)
	}
	return filled, usedDatasource, nil
}

func joinInputs(inputs []dashboardInput) string {
	names := make([]string, len(inputs))
	for i, in := range inputs {
		names[i] = in.String()
	}
	return strings.Join(names, ", ")
}

func inputFlags(inputs []dashboardInput) string {
	var b strings.Builder
	for _, in := range inputs {
		fmt.Fprintf(&b, " --input %s=<value>", in.Name)
	}
	return b.String()
}

// mapStrings returns a copy of a decoded JSON value with f applied to its
// string values. Object keys are left as they are, as is __inputs.
func mapStrings(v any, f func(string) string) any {
	switch t := v.(type) {
	case string:
		return f(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, child := range t {
			if k == "__inputs" {
				out[k] = child
				continue
			}
			out[k] = mapStrings(child, f)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, child := range t {
			out[i] = mapStrings(child, f)
		}
		return out
	default:
		return v
	}
}

// setDatasourceVariables makes uid the default of the dashboard's datasource
// variables, and reports whether it has any.
func setDatasourceVariables(dash map[string]any, uid string, source installSource) (bool, error) {
	templating, _ := dash["templating"].(map[string]any)
	list, _ := templating["list"].([]any)
	var variables []map[string]any
	types := map[string]bool{}
	for _, v := range list {
		if v, ok := v.(map[string]any); ok && v["type"] == "datasource" {
			variables = append(variables, v)
			kind, _ := v["query"].(string)
			types[kind] = true
		}
	}
	if len(types) > 1 {
		return false, installError(gcxerrors.ExitUsageError, "One datasource per type required",
			source.String()+" has datasource variables of different types, so --datasource can't set them all.",
			"Install it without --datasource, and pick each datasource in the dashboard: gcx dashboards install "+source.flag())
	}
	for _, v := range variables {
		v["current"] = map[string]any{"text": uid, "value": uid}
	}
	return len(variables) > 0, nil
}

// libraryPanels lists the library panels the dashboard's panels use, in
// order, with their names from __elements when the panels don't name them.
func libraryPanels(dash map[string]any) []libraryPanelRef {
	elements, _ := dash["__elements"].(map[string]any)
	var refs []libraryPanelRef
	seen := map[string]bool{}
	var walk func(panels []any)
	walk = func(panels []any) {
		for _, p := range panels {
			panel, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if lp, ok := panel["libraryPanel"].(map[string]any); ok {
				if uid, _ := lp["uid"].(string); uid != "" && !seen[uid] {
					seen[uid] = true
					name, _ := lp["name"].(string)
					if element, ok := elements[uid].(map[string]any); ok && name == "" {
						name, _ = element["name"].(string)
					}
					refs = append(refs, libraryPanelRef{UID: uid, Name: name})
				}
			}
			if nested, ok := panel["panels"].([]any); ok {
				walk(nested)
			}
		}
	}
	if panels, ok := dash["panels"].([]any); ok {
		walk(panels)
	}
	return refs
}

// checkLibraryPanels refuses a dashboard whose library panels the stack
// doesn't have: unlike Grafana's Import, install doesn't create them, and
// the panels would be missing.
func checkLibraryPanels(ctx context.Context, cfg config.NamespacedRESTConfig, p *preparedDashboard, source installSource) error {
	if len(p.LibraryPanels) == 0 {
		return nil
	}
	client, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return err
	}
	base := strings.TrimSuffix(cfg.Host, "/")
	var missing []string
	for _, lp := range p.LibraryPanels {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/library-elements/"+url.PathEscape(lp.UID), nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("could not check library panel %s: %w", lp, err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		_ = res.Body.Close()
		switch res.StatusCode {
		case http.StatusOK:
		case http.StatusNotFound:
			missing = append(missing, lp.String())
		default:
			return fmt.Errorf("could not check library panel %s: Grafana returned %s", lp, res.Status)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return installError(gcxerrors.ExitGeneralError, "Library panels missing",
		fmt.Sprintf("%s uses library panels that this stack doesn't have: %s. install doesn't create library panels.",
			source, strings.Join(missing, ", ")),
		"Import the dashboard in Grafana instead, which creates them: Dashboards > New > Import")
}

// wholeNumber reads a JSON or YAML number that is a whole number.
func wholeNumber(v any) (int, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i), true
		}
		f, err := n.Float64()
		if err != nil {
			return 0, false
		}
		return wholeFloat(f)
	case float64:
		return wholeFloat(n)
	case int64:
		return int(n), true
	case int:
		return n, true
	case uint64:
		if n <= math.MaxInt32 {
			return int(n), true
		}
	}
	return 0, false
}

func wholeFloat(f float64) (int, bool) {
	if f != math.Trunc(f) || math.Abs(f) > math.MaxInt32 {
		return 0, false
	}
	return int(f), true
}

// installRun is how install may replace an installed dashboard, and where
// it asks for confirmation.
type installRun struct {
	force          bool
	includeManaged bool
	in             io.Reader
	out            io.Writer
}

// install creates the dashboard, or updates the one installed under its UID
// following the revision rules.
func install(
	ctx context.Context, client native.Client, desc resources.Descriptor,
	p *preparedDashboard, source installSource, run installRun,
) (installResult, error) {
	result := installResult{
		SingleMutation: cmdio.NewSingleMutation("", cmdio.MutationTarget{Kind: desc.Kind, Name: p.UID}),
		Title:          p.Title, Revision: p.Revision, Source: source,
	}
	message := installMessage(source, p.Revision)

	existing, err := client.Get(ctx, desc, p.UID, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		obj, err := buildInstallManifest(p, desc, nil, message)
		if err != nil {
			return result, err
		}
		grafanameta.GrantCreatorPermissions(obj)
		// Grafana's own clients skip schema validation on save, which would
		// reject dashboards that its Import page takes.
		created, err := client.Create(ctx, desc, obj, metav1.CreateOptions{FieldValidation: metav1.FieldValidationIgnore})
		if err != nil {
			return result, err
		}
		changed := true
		result.Action, result.Changed = installCreated, &changed
		setInstallTarget(&result, created)
		return result, nil
	}
	if err != nil {
		return result, err
	}

	action, previous, conflict, err := planInstall(existing, p, source, run.includeManaged)
	if err != nil {
		return result, err
	}
	if conflict != nil {
		if err := confirmReplace(run, p.UID, conflict); err != nil {
			return result, err
		}
	}
	result.PreviousRevision = &previous
	// The same revision in another folder is a move.
	moved := p.Folder != "" && p.Folder != existing.GetAnnotations()[grafanameta.AnnoKeyFolder]
	if action == installUnchanged && !moved && !run.force {
		changed := false
		result.Action, result.Changed = installUnchanged, &changed
		setInstallTarget(&result, existing)
		return result, nil
	}

	obj, err := buildInstallManifest(p, desc, existing, message)
	if err != nil {
		return result, err
	}
	updated, err := client.Update(ctx, desc, obj, metav1.UpdateOptions{FieldValidation: metav1.FieldValidationIgnore})
	if err != nil {
		return result, installUpdateError(p.UID, err)
	}
	result.Action = installUpdated
	// Grafana bumps the generation when the dashboard changes.
	if before, after := existing.GetGeneration(), updated.GetGeneration(); before > 0 && after > 0 {
		changed := after != before
		result.Changed = &changed
	}
	setInstallTarget(&result, updated)
	return result, nil
}

// installMessage is the message of the version install saves, in the
// dashboard's history. Files are named without their directory.
func installMessage(source installSource, revision int) string {
	from := source.String()
	switch {
	case source.Kind == "file" && source.Path == "-":
		from = "a dashboard from stdin"
	case source.Kind == "file":
		from = filepath.Base(source.Path)
	}
	if revision > 0 {
		return fmt.Sprintf("Installed revision %d of %s with gcx", revision, from)
	}
	return fmt.Sprintf("Installed %s with gcx", from)
}

// buildInstallManifest builds the Dashboard to write. An update starts from
// the installed dashboard's labels and annotations, so its manager, folder
// and other metadata stay, without the fields Grafana sets itself.
func buildInstallManifest(p *preparedDashboard, desc resources.Descriptor, existing *unstructured.Unstructured, message string) (*unstructured.Unstructured, error) {
	kind := desc.Kind
	if kind == "" {
		kind = "Dashboard"
	}
	meta := map[string]any{"name": p.UID}
	annotations := map[string]string{}
	labels := map[string]string{}
	if existing != nil {
		meta["resourceVersion"] = existing.GetResourceVersion()
		maps.Copy(annotations, existing.GetAnnotations())
		maps.Copy(labels, existing.GetLabels())
		for _, k := range []string{grafanameta.AnnoKeyCreatedBy, grafanameta.AnnoKeyUpdatedBy, grafanameta.AnnoKeyUpdatedTimestamp} {
			delete(annotations, k)
		}
		delete(labels, grafanameta.LabelKeyDeprecatedInternalID)
	}
	if p.Folder != "" {
		annotations[grafanameta.AnnoKeyFolder] = p.Folder
	}
	annotations[annoKeyMessage] = message

	// A JSON round trip gives the manifest the value types unstructured
	// objects hold, such as int64 rather than json.Number.
	data, err := json.Marshal(map[string]any{
		"apiVersion": desc.GroupVersion.String(),
		"kind":       kind,
		"metadata":   meta,
		"spec":       p.Spec,
	})
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{}
	if err := obj.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	obj.SetAnnotations(annotations)
	if len(labels) > 0 {
		obj.SetLabels(labels)
	}
	return obj, nil
}

func setInstallTarget(result *installResult, obj *unstructured.Unstructured) {
	if obj == nil {
		return
	}
	result.Target.UID = string(obj.GetUID())
	result.Target.Namespace = obj.GetNamespace()
}

// installUpdateError explains an update conflict: the dashboard changed
// while install ran, and running it again re-checks it.
func installUpdateError(uid string, err error) error {
	if !apierrors.IsConflict(err) {
		return err
	}
	code := gcxerrors.ExitGeneralError
	return &gcxerrors.DetailedError{
		Summary:     "Dashboard changed during install",
		Details:     fmt.Sprintf("dashboard %q changed while it was being installed.", uid),
		Parent:      err,
		Suggestions: []string{"Run the same install command again"},
		ExitCode:    &code,
	}
}

// managerName is the name of a tool Grafana knows as a manager.
func managerName(kind grafanameta.ManagerKind) string {
	switch kind {
	case grafanameta.ManagerKindRepo:
		return "Git Sync"
	case grafanameta.ManagerKindTerraform:
		return "Terraform"
	case grafanameta.ManagerKindPlugin:
		return "a plugin"
	case grafanameta.ManagerKindClassicFP:
		return "file provisioning"
	case grafanameta.ManagerKindKubectl:
		return "kubectl"
	default:
		return "another tool"
	}
}

// installConflict is why replacing the installed dashboard needs the
// person's confirmation, or --force.
type installConflict struct {
	summary     string
	details     string
	suggestions []string
}

// planInstall decides what installing over existing does: update it, or
// leave it unchanged. Replacing anything but an older revision of the same
// dashboard is a conflict to confirm, and a dashboard that a tool other than
// gcx manages is refused, unless includeManaged.
func planInstall(
	existing *unstructured.Unstructured, p *preparedDashboard, source installSource, includeManaged bool,
) (string, int, *installConflict, error) {
	if acc, err := grafanameta.MetaAccessor(existing); err == nil && !includeManaged {
		if m, ok := acc.GetManagerProperties(); ok && m.Kind != resources.ResourceManagerKind {
			manager := managerName(m.Kind)
			return "", 0, nil, installError(gcxerrors.ExitGeneralError, "Dashboard managed by another tool",
				fmt.Sprintf("Dashboard %q is managed by %s, so install doesn't replace it.", p.UID, manager),
				"Change it where "+manager+" manages it",
				fmt.Sprintf("Install a copy: gcx dashboards install %s --uid <new-uid>", source.flag()),
				fmt.Sprintf("Replace it anyway, which %s may reject or revert: gcx dashboards install %s --include-managed", manager, source.flag()))
		}
	}
	spec, _ := existing.Object["spec"].(map[string]any)
	previous, _ := wholeNumber(spec["revision"])
	if previous < 0 {
		previous = 0
	}
	installedCatalogID, _ := wholeNumber(spec[grafanaComIDField])
	conflict := func(summary, details string) *installConflict {
		return &installConflict{summary: summary, details: details, suggestions: []string{
			fmt.Sprintf("Replace it without asking: gcx dashboards install %s --force", source.flag()),
			fmt.Sprintf("In scripts and agents, answer yes instead, which leaves the same revision alone on later runs: "+
				"GCX_AUTO_APPROVE=true gcx dashboards install %s", source.flag()),
			fmt.Sprintf("Install a copy instead: gcx dashboards install %s --uid <new-uid>", source.flag()),
		}}
	}

	switch {
	case previous == 0:
		return installUpdated, 0, conflict("Installed revision unknown", fmt.Sprintf(
			"Dashboard %q has no revision%s, so install can't tell whether %s is newer. "+
				"Saving a dashboard in Grafana removes its revision, and changes made there would be lost.",
			p.UID, lastSaved(existing), source)), nil
	case installedCatalogID != p.CatalogID:
		return installUpdated, previous, conflict("Another dashboard installed", fmt.Sprintf(
			"Dashboard %q holds %s, a different dashboard from %s.", p.UID, catalogOrigin(installedCatalogID), source)), nil
	case p.Revision == 0:
		return installUpdated, previous, conflict("Source revision unknown", fmt.Sprintf(
			"%s has no revision, so install can't tell whether it's newer than revision %d of dashboard %q.", source, previous, p.UID)), nil
	case previous > p.Revision:
		c := conflict("Newer revision installed", fmt.Sprintf(
			"Dashboard %q has revision %d, newer than revision %d from %s.", p.UID, previous, p.Revision, source))
		c.suggestions = append(c.suggestions, "List its versions: gcx dashboards list-versions "+p.UID)
		return installUpdated, previous, c, nil
	case previous == p.Revision:
		return installUnchanged, previous, nil, nil
	}
	return installUpdated, previous, nil, nil
}

// lastSaved says when, and by whom, Grafana last saved a dashboard, to help
// decide whether to replace it.
func lastSaved(obj *unstructured.Unstructured) string {
	annotations := obj.GetAnnotations()
	when, who := annotations[grafanameta.AnnoKeyUpdatedTimestamp], annotations[grafanameta.AnnoKeyUpdatedBy]
	switch {
	case when != "" && who != "":
		return fmt.Sprintf(" (last saved %s by %s)", when, who)
	case when != "":
		return fmt.Sprintf(" (last saved %s)", when)
	}
	return ""
}

// confirmReplace asks before install replaces a dashboard it can't tell is
// an older revision, through gcx's shared confirmation: --force or
// GCX_AUTO_APPROVE skips the question, agent mode needs one of them, and a no
// cancels the install. --force also installs the same revision again, so a
// caller that keeps it rewrites the dashboard on every run, while
// GCX_AUTO_APPROVE only answers this question.
func confirmReplace(run installRun, uid string, c *installConflict) error {
	ok, err := providers.ConfirmDestructive(run.in, run.out, run.force, c.details+" Replace it?")
	usage := gcxerrors.ExitUsageError
	switch {
	case errors.Is(err, providers.ErrAgentModeRequiresForce):
		return &gcxerrors.DetailedError{
			Summary: c.summary, Details: c.details + " In agent mode, replacing it needs --force or GCX_AUTO_APPROVE=true.",
			Parent: err, Suggestions: c.suggestions, ExitCode: &usage,
		}
	case err != nil:
		return &gcxerrors.DetailedError{
			Summary: c.summary, Details: c.details + " There's no interactive input to confirm replacing it.",
			Parent: err, Suggestions: c.suggestions, ExitCode: &usage,
		}
	case !ok:
		cancelled := gcxerrors.ExitCancelled
		return &gcxerrors.DetailedError{
			Summary:  gcxerrors.SummaryOperationCancelled,
			Details:  fmt.Sprintf("Dashboard %q wasn't replaced.", uid),
			ExitCode: &cancelled,
		}
	}
	return nil
}

func catalogOrigin(id int) string {
	if id > 0 {
		return fmt.Sprintf("grafana.com dashboard %d", id)
	}
	return "a dashboard that's not from grafana.com"
}
