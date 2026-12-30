package k6

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/docs"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// ---------------------------------------------------------------------------
// Name resolution helpers
// ---------------------------------------------------------------------------

// resolveProject resolves a <id-or-name> argument to a project ID.
func resolveProject(cmd *cobra.Command, client API, arg string) (int, error) {
	id, err := strconv.Atoi(arg)
	if err == nil {
		return id, nil
	}
	// Not numeric — look up by name.
	p, err := client.GetProjectByName(cmd.Context(), arg)
	if err != nil {
		return 0, err
	}
	return p.ID, nil
}

// resolveLoadTest resolves a load test by ID flag or by name+project-id.
func resolveLoadTest(cmd *cobra.Command, client API, idFlag, projectID int, nameArg string) (*LoadTest, error) {
	ctx := cmd.Context()
	if idFlag != 0 {
		return client.GetLoadTest(ctx, idFlag)
	}
	if nameArg == "" {
		return nil, errors.New("either a test name argument or --id is required")
	}
	if projectID != 0 {
		return client.GetLoadTestByName(ctx, projectID, nameArg)
	}
	// No project-id: scan all tests.
	all, err := client.ListLoadTests(ctx)
	if err != nil {
		return nil, err
	}
	for i := range all {
		if all[i].Name == nameArg {
			return &all[i], nil
		}
	}
	return nil, fmt.Errorf("load test %q not found (use --project-id to narrow search)", nameArg)
}

// resolveLoadTestArg resolves a <id-or-name> argument to a LoadTest.
func resolveLoadTestArg(cmd *cobra.Command, client API, arg string, projectID int) (*LoadTest, error) {
	id, err := strconv.Atoi(arg)
	if err == nil {
		return client.GetLoadTest(cmd.Context(), id)
	}
	return resolveLoadTest(cmd, client, 0, projectID, arg)
}

// requireNameOrID returns the name arg or validates that --id was provided.
func requireNameOrID(idFlag int, args []string) (string, error) {
	if len(args) > 0 {
		return args[0], nil
	}
	if idFlag != 0 {
		return "", nil
	}
	return "", errors.New("either a name argument or --id flag is required")
}

// resolveTestCreateInput gathers name, projectID and script from flags or file input.
func resolveTestCreateInput(cmd *cobra.Command, opts *testsCreateOpts) (string, int, string, error) {
	if opts.File != "" {
		return resolveTestCreateFromFile(cmd, opts)
	}
	return resolveTestCreateFromFlags(opts)
}

func resolveTestCreateFromFile(cmd *cobra.Command, opts *testsCreateOpts) (string, int, string, error) {
	data, err := readFileOrStdin(cmd, opts.File)
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to read file: %w", err)
	}
	var lt LoadTest
	if err := decodeYAMLOrJSON(data, &lt); err != nil {
		return "", 0, "", fmt.Errorf("failed to parse input: %w", err)
	}
	name := opts.Name
	if lt.Name != "" {
		name = lt.Name
	}
	projectID := opts.ProjectID
	if lt.ProjectID != 0 {
		projectID = lt.ProjectID
	}
	if projectID == 0 {
		return "", 0, "", errors.New("--project-id is required")
	}
	return name, projectID, lt.Script, nil
}

func resolveTestCreateFromFlags(opts *testsCreateOpts) (string, int, string, error) {
	if opts.Name == "" {
		return "", 0, "", errors.New("--name is required when --filename is not provided")
	}
	if opts.Script == "" {
		return "", 0, "", errors.New("--script is required when --filename is not provided")
	}
	if opts.ProjectID == 0 {
		return "", 0, "", errors.New("--project-id is required")
	}
	scriptBytes, err := os.ReadFile(opts.Script)
	if err != nil {
		return "", 0, "", fmt.Errorf("failed to read script file: %w", err)
	}
	return opts.Name, opts.ProjectID, string(scriptBytes), nil
}

// readFileOrStdin reads a file path, or stdin when path is "-".
func readFileOrStdin(cmd *cobra.Command, path string) ([]byte, error) {
	if path == "-" {
		return io.ReadAll(cmd.InOrStdin())
	}
	return os.ReadFile(path)
}

// decodeYAMLOrJSON decodes YAML or JSON data into the target.
func decodeYAMLOrJSON(data []byte, target any) error {
	codec := format.NewYAMLCodec()
	return codec.Decode(strings.NewReader(string(data)), target)
}

// ---------------------------------------------------------------------------
// projects commands
// ---------------------------------------------------------------------------

func newProjectsCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "projects",
		Short:   "Manage k6 Cloud projects.",
		Aliases: []string{"project", "proj"},
	}
	cmd.AddCommand(
		newProjectsListCommand(loader),
		newProjectsGetCommand(loader),
		newProjectsCreateCommand(loader),
		newProjectsUpdateCommand(loader),
		newProjectsDeleteCommand(loader),
		newListAllowedLoadZonesCommand(loader),
		newUpdateAllowedLoadZonesCommand(loader),
		newProjectsGetLimitsCommand(loader),
		newProjectsUpdateLimitsCommand(loader),
		newProjectsListLabelsCommand(loader),
		newProjectsUpdateLabelsCommand(loader),
	)
	return cmd
}

type projectsListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *projectsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, ProjectTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newProjectsListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &projectsListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List k6 Cloud projects.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			crud, ns, err := NewTypedCRUDProject(ctx, loader)
			if err != nil {
				return err
			}
			typedObjs, err := crud.List(ctx, opts.Limit)
			if err != nil {
				return err
			}

			// Extract projects from TypedObject
			projects := make([]Project, len(typedObjs))
			for i := range typedObjs {
				projects[i] = typedObjs[i].Spec
			}

			if opts.IO.OutputFormat == "table" || opts.IO.OutputFormat == "wide" {
				return opts.IO.Encode(cmd.OutOrStdout(), projects)
			}
			var objs []unstructured.Unstructured
			for _, p := range projects {
				res, err := ToResource(p, ns)
				if err != nil {
					return fmt.Errorf("failed to convert project %d to resource: %w", p.ID, err)
				}
				objs = append(objs, res.ToUnstructured())
			}
			return opts.IO.Encode(cmd.OutOrStdout(), objs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func ProjectTable() cmdio.Table[Project] {
	return cmdio.Table[Project]{Columns: []cmdio.Column[Project]{
		{Header: "ID", Content: func(p Project) string { return strconv.Itoa(p.ID) }},
		{Header: "NAME", Content: func(p Project) string { return p.Name }},
		{Header: "DEFAULT", Content: func(p Project) string {
			if p.IsDefault {
				return "yes"
			}
			return "-"
		}},
		{Header: "FOLDER UID", Visible: cmdio.WideOnly, Content: func(p Project) string { return cmdio.OrDash(p.GrafanaFolderUID) }},
		{Header: "CREATED", Content: func(p Project) string { return tableTimestamp(p.Created) }},
		{Header: "UPDATED", Visible: cmdio.WideOnly, Content: func(p Project) string { return tableTimestamp(p.Updated) }},
	}}
}

type projectsGetOpts struct {
	IO cmdio.Options
}

func (o *projectsGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newProjectsGetCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &projectsGetOpts{}
	cmd := &cobra.Command{
		Use:   "get <id-or-name>",
		Short: "Get a single k6 project by ID or name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, ns, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			id, parseErr := strconv.Atoi(args[0])
			var p *Project
			if parseErr == nil {
				p, err = client.GetProject(ctx, id)
			} else {
				p, err = client.GetProjectByName(ctx, args[0])
			}
			if err != nil {
				return err
			}
			res, convErr := ToResource(*p, ns)
			if convErr != nil {
				return fmt.Errorf("failed to convert project to resource: %w", convErr)
			}
			obj := res.ToUnstructured()
			return opts.IO.Encode(cmd.OutOrStdout(), &obj)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type projectsCreateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *projectsCreateOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the project manifest (use - for stdin)")
}

func newProjectsCreateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &projectsCreateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new k6 project from a file.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			client, ns, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			var reader io.Reader
			if opts.File == "-" {
				reader = cmd.InOrStdin()
			} else {
				f, err := os.Open(opts.File)
				if err != nil {
					return fmt.Errorf("failed to open file %s: %w", opts.File, err)
				}
				defer f.Close()
				reader = f
			}

			yamlCodec := format.NewYAMLCodec()
			var obj unstructured.Unstructured
			if err := yamlCodec.Decode(reader, &obj); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}

			res, err := resources.FromUnstructured(&obj)
			if err != nil {
				return fmt.Errorf("failed to build resource from input: %w", err)
			}

			p, err := FromResource(res)
			if err != nil {
				return fmt.Errorf("failed to convert resource to project: %w", err)
			}

			created, err := client.CreateProject(ctx, p.Name)
			if err != nil {
				return fmt.Errorf("failed to create project: %w", err)
			}

			createdRes, err := ToResource(*created, ns)
			if err != nil {
				return fmt.Errorf("failed to convert created project to resource: %w", err)
			}

			// Status note goes to stderr: stdout carries exactly one result
			// document (the created object) for both humans and agents.
			cmdio.Success(cmd.ErrOrStderr(), "Created project %q (id=%d)", created.Name, created.ID)
			createdObj := createdRes.ToUnstructured()
			return opts.IO.Encode(cmd.OutOrStdout(), &createdObj)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type projectsUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *projectsUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated project " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the project manifest (use - for stdin)")
}

func newProjectsUpdateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &projectsUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update <id-or-name>",
		Short: "Update a k6 project.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			id, err := resolveProject(cmd, client, args[0])
			if err != nil {
				return err
			}

			var reader io.Reader
			if opts.File == "-" {
				reader = cmd.InOrStdin()
			} else {
				f, err := os.Open(opts.File)
				if err != nil {
					return fmt.Errorf("failed to open file %s: %w", opts.File, err)
				}
				defer f.Close()
				reader = f
			}

			yamlCodec := format.NewYAMLCodec()
			var obj unstructured.Unstructured
			if err := yamlCodec.Decode(reader, &obj); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}

			res, err := resources.FromUnstructured(&obj)
			if err != nil {
				return fmt.Errorf("failed to build resource from input: %w", err)
			}

			p, err := FromResource(res)
			if err != nil {
				return fmt.Errorf("failed to convert resource to project: %w", err)
			}

			if err := client.UpdateProject(ctx, id, p.Name); err != nil {
				return fmt.Errorf("failed to update project: %w", err)
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "project", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type projectsDeleteOpts struct {
	IO cmdio.Options
}

func (o *projectsDeleteOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Deleted project " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func newProjectsDeleteCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &projectsDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <id-or-name>",
		Short: "Delete a k6 project.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			id, err := resolveProject(cmd, client, args[0])
			if err != nil {
				return err
			}
			if err := client.DeleteProject(ctx, id); err != nil {
				return err
			}
			result := cmdio.NewSingleMutation("deleted", cmdio.MutationTarget{Kind: "project", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// tests commands
// ---------------------------------------------------------------------------

func newTestsCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "load-tests",
		Short:   "Manage k6 Cloud load tests.",
		Aliases: []string{"tests", "test"},
	}
	cmd.AddCommand(
		newTestsListCommand(loader),
		newTestsGetCommand(loader),
		newTestsCreateCommand(loader),
		newTestsUpdateCommand(loader),
		newTestsUpdateScriptCommand(loader),
		newTestsDeleteCommand(loader),
		newTestsDeleteScheduleCommand(loader),
		newLoadTestsMoveCommand(loader),
		newLoadTestsStartCommand(loader),
		newLoadTestsGetScheduleCommand(loader),
		newLoadTestsGetScriptCommand(loader),
		newTestsListMetricsCommand(loader),
		newTestsMetricsQueryCommand(loader),
	)
	return cmd
}

type testsListOpts struct {
	IO        cmdio.Options
	ProjectID int
	Limit     int64
}

func (o *testsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, LoadTestTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.ProjectID, "project-id", 0, "Filter by project ID")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newTestsListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testsListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List k6 Cloud load tests.",
		Long:  "List load tests from k6 Cloud. With --project-id, the server returns tests from that project only. Without it, the command lists tests across projects.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			var tests []LoadTest
			if opts.ProjectID != 0 {
				tests, err = client.ListLoadTestsByProject(ctx, opts.ProjectID)
				if err != nil {
					return err
				}
				if l := int(opts.Limit); l > 0 && len(tests) > l {
					tests = tests[:l]
				}
			} else {
				tests, err = client.ListLoadTestsWithLimit(ctx, int(opts.Limit))
				if err != nil {
					return err
				}
			}
			return opts.IO.Encode(cmd.OutOrStdout(), tests)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func LoadTestTable() cmdio.Table[LoadTest] {
	return cmdio.Table[LoadTest]{Columns: []cmdio.Column[LoadTest]{
		{Header: "ID", Content: func(t LoadTest) string { return strconv.Itoa(t.ID) }},
		{Header: "NAME", Content: func(t LoadTest) string { return t.Name }},
		{Header: "PROJECT", Content: func(t LoadTest) string { return strconv.Itoa(t.ProjectID) }},
		{Header: "CREATED", Content: func(t LoadTest) string { return tableTimestamp(t.Created) }},
		{Header: "UPDATED", Visible: cmdio.WideOnly, Content: func(t LoadTest) string { return tableTimestamp(t.Updated) }},
	}}
}

type testsGetOpts struct {
	IO        cmdio.Options
	ProjectID int
}

func (o *testsGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.ProjectID, "project-id", 0, "Project ID (required when looking up by name)")
}

func newTestsGetCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testsGetOpts{}
	cmd := &cobra.Command{
		Use:   "get <id-or-name>",
		Short: "Get a single k6 load test by ID or name.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			// Resolve by ID or name.
			test, err := resolveLoadTestArg(cmd, client, args[0], opts.ProjectID)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), test)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type testsCreateOpts struct {
	IO        cmdio.Options
	File      string
	Name      string
	Script    string
	ProjectID int
}

func (o *testsCreateOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the test definition (JSON/YAML)")
	flags.StringVar(&o.Name, "name", "", "Test name (required when --filename not used)")
	flags.StringVar(&o.Script, "script", "", "Path to k6 script file (required when --filename not used)")
	flags.IntVar(&o.ProjectID, "project-id", 0, "Project ID (required when --filename not used)")
}

func newTestsCreateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testsCreateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a new k6 load test.",
		Long: `Create a new k6 load test.

Note: running the created test in Grafana Cloud consumes billable Virtual User
Hours (VUh). See ` + docs.PerformanceTestingInvoice + `.`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			name, projectID, scriptContent, err := resolveTestCreateInput(cmd, opts)
			if err != nil {
				return err
			}

			test, err := client.CreateLoadTest(ctx, name, projectID, scriptContent)
			if err != nil {
				return err
			}

			// Status note goes to stderr: stdout carries exactly one result
			// document (the created object) for both humans and agents.
			cmdio.Success(cmd.ErrOrStderr(), "Created load test %q (id=%d)", test.Name, test.ID)
			return opts.IO.Encode(cmd.OutOrStdout(), test)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type testsUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *testsUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated load test " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the test definition (JSON/YAML)")
}

func newTestsUpdateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testsUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a k6 load test from a file.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid load test ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			var lt LoadTest
			if err := decodeYAMLOrJSON(data, &lt); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}

			if err := client.UpdateLoadTest(ctx, id, lt.Name, lt.Script); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "load-test", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type testsUpdateScriptOpts struct {
	IO   cmdio.Options
	File string
}

func (o *testsUpdateScriptOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated script for load test " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "k6 script file to upload")
}

func newTestsUpdateScriptCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testsUpdateScriptOpts{}
	cmd := &cobra.Command{
		Use:   "update-script <id>",
		Short: "Update the script of a k6 load test from a file.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid load test ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read script file: %w", err)
			}

			if err := client.UpdateLoadTestScript(ctx, id, string(data)); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated-script", cmdio.MutationTarget{Kind: "load-test", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// deleteByIDSpec parameterizes newDeleteByIDCommand: a delete-style command
// that takes exactly one numeric ID argument and dispatches a single client
// call. Only naming, the mutation envelope fields, and the API call vary.
type deleteByIDSpec struct {
	use         string
	short       string
	idLabel     string // subject label in the "invalid <label> ID" parse error
	operation   string // SingleMutation operation, e.g. "deleted"
	targetKind  string // SingleMutation target kind, e.g. "load-test"
	successText func(m cmdio.SingleMutation) string
	deleteFn    func(ctx context.Context, client API, id int) error
}

func newDeleteByIDCommand(loader CloudConfigLoader, spec deleteByIDSpec) *cobra.Command {
	opts := &cmdio.Options{}
	cmd := &cobra.Command{
		Use:   spec.use,
		Short: spec.short,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid %s ID: %w", spec.idLabel, err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			if err := spec.deleteFn(ctx, client, id); err != nil {
				return err
			}
			result := cmdio.NewSingleMutation(spec.operation, cmdio.MutationTarget{Kind: spec.targetKind, ID: strconv.Itoa(id)})
			return opts.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.RegisterCustomCodec("text", singleMutationTextCodec(spec.successText))
	opts.DefaultFormat("text")
	opts.BindFlags(cmd.Flags())
	return cmd
}

func newTestsDeleteCommand(loader CloudConfigLoader) *cobra.Command {
	return newDeleteByIDCommand(loader, deleteByIDSpec{
		use:        "delete <id>",
		short:      "Delete a k6 load test.",
		idLabel:    "load test",
		operation:  "deleted",
		targetKind: "load-test",
		successText: func(m cmdio.SingleMutation) string {
			return "Deleted load test " + m.Target.ID
		},
		deleteFn: func(ctx context.Context, client API, id int) error {
			return client.DeleteLoadTest(ctx, id)
		},
	})
}

// newTestsDeleteScheduleCommand deletes a load test's schedule. The schedule is
// a singleton sub-resource addressed by the parent load test's ID, so the
// command is an operation-subject compound under `load-tests` rather than a
// leaf of the `schedules` group (whose siblings take a schedule's own ID).
func newTestsDeleteScheduleCommand(loader CloudConfigLoader) *cobra.Command {
	return newDeleteByIDCommand(loader, deleteByIDSpec{
		use:        "delete-schedule <load-test-id>",
		short:      "Delete the schedule for a k6 load test.",
		idLabel:    "load test",
		operation:  "deleted-schedule",
		targetKind: "load-test",
		successText: func(m cmdio.SingleMutation) string {
			return "Deleted schedule for load test " + m.Target.ID
		},
		deleteFn: func(ctx context.Context, client API, id int) error {
			return client.DeleteScheduleByLoadTest(ctx, id)
		},
	})
}

// ---------------------------------------------------------------------------
// runs commands (backward-compat run-history surface; consolidation with the
// test-run group is pending an operator decision)
// ---------------------------------------------------------------------------

func newRunsCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "Manage k6 test runs.",
	}
	cmd.AddCommand(
		newRunsListCommand(loader),
		newRunsGetCommand(loader),
		newRunsUpdateCommand(loader),
		newRunsDeleteCommand(loader),
		newRunsAbortCommand(loader),
		newRunsGetDistributionCommand(loader),
		newRunsGetScriptCommand(loader),
		newRunsStarCommand(loader),
		newRunsUnstarCommand(loader),
		newRunsListMetricsCommand(loader),
		newRunsListSeriesCommand(loader),
		newRunsListLabelsCommand(loader),
		newRunsMetricsQueryCommand(loader),
		newRunsListLogsCommand(loader),
		newRunsTracesCommand(loader),
		newRunsArtifactsCommand(loader),
		newRunsWaitCommand(loader),
		newRunsGetInsightsCommand(loader),
	)
	return cmd
}

type runsListOpts struct {
	IO        cmdio.Options
	ProjectID int
	TestID    int
	Limit     int64
	After     string
	Before    string
}

func (o *runsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, TestRunTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.ProjectID, "project-id", 0, "Project ID (required when looking up by name)")
	flags.IntVar(&o.TestID, "id", 0, "Load test ID (skip name lookup)")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of runs to return (0 for all)")
	flags.StringVar(&o.After, "created-after", "", "Include runs created after this RFC3339 time")
	flags.StringVar(&o.Before, "created-before", "", "Include runs created before this RFC3339 time")
}

func newRunsListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &runsListOpts{}
	cmd := &cobra.Command{
		Use:   "list [id-or-name]",
		Short: "List k6 Cloud test runs.",
		Long: "List k6 Cloud test runs. With no argument, list runs across the stack. " +
			"With an ID or name argument, or with --id, list runs for one load test. " +
			"Both list forms use the same result fields. Table output uses result, then legacy result_status, or - when neither is present. " +
			"JSON omits absent result and result_status keys. " +
			"Use JSON or YAML to inspect options.thresholds as configuration, not evaluated results. " +
			"The --created-after and --created-before flags apply only to the global list.",
		Example: "  gcx k6 runs list\n" +
			"  gcx k6 runs list --created-after 2026-09-01T00:00:00Z --limit 50\n" +
			"  gcx k6 runs list 12345",
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.Limit < 0 {
				return fmt.Errorf("invalid --limit %d: expected 0 or more", opts.Limit)
			}
			for name, value := range map[string]string{"created-after": opts.After, "created-before": opts.Before} {
				if value != "" {
					if _, err := time.Parse(time.RFC3339, value); err != nil {
						return fmt.Errorf("invalid --%s %q: expected RFC3339", name, value)
					}
				}
			}
			if opts.After != "" && opts.Before != "" {
				after, _ := time.Parse(time.RFC3339, opts.After)
				before, _ := time.Parse(time.RFC3339, opts.Before)
				if !after.Before(before) {
					return errors.New("--created-after must be before --created-before")
				}
			}
			global := opts.TestID == 0 && len(args) == 0
			if global && opts.ProjectID != 0 {
				return gcxerrors.NewCommandUsageError(cmd, "--project-id requires a load test name argument; use gcx k6 runs list <name> --project-id <id>", nil)
			}
			if !global && (opts.After != "" || opts.Before != "") {
				return errors.New("--created-after and --created-before are only valid for the global run list")
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			if global {
				runs, err := client.ListAllTestRuns(ctx, TestRunListParams{
					Top:           int(opts.Limit),
					CreatedAfter:  opts.After,
					CreatedBefore: opts.Before,
				})
				if err != nil {
					return err
				}
				if err := opts.IO.Encode(cmd.OutOrStdout(), runs.statusValues); err != nil {
					return err
				}
				if runs.Count > len(runs.Value) {
					total := runs.Count
					meta := cmdio.AttachListMeta(&cmdio.ListMeta{
						Truncated: true,
						Returned:  len(runs.Value),
						Total:     &total,
					}, os.Args)
					cmdio.EmitListTruncationHint(cmd.ErrOrStderr(), meta)
				}
				return nil
			}
			var loadTestID int
			switch {
			case opts.TestID != 0:
				loadTestID = opts.TestID
			case len(args) == 1:
				id, parseErr := strconv.Atoi(args[0])
				if parseErr == nil {
					loadTestID = id
				} else {
					test, resolveErr := resolveLoadTest(cmd, client, 0, opts.ProjectID, args[0])
					if resolveErr != nil {
						return resolveErr
					}
					loadTestID = test.ID
				}
			default:
				return errors.New("either a load test ID/name argument or --id is required")
			}

			runs, err := client.ListTestRunsWithLimit(ctx, loadTestID, int(opts.Limit))
			if err != nil {
				return err
			}
			runs = adapter.TruncateSlice(runs, opts.Limit)
			return opts.IO.Encode(cmd.OutOrStdout(), runs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func TestRunTable() cmdio.Table[TestRunStatus] {
	return cmdio.Table[TestRunStatus]{Columns: []cmdio.Column[TestRunStatus]{
		{Header: "ID", Content: func(r TestRunStatus) string { return strconv.Itoa(r.ID) }},
		{Header: "TEST ID", Content: func(r TestRunStatus) string { return strconv.Itoa(r.TestID) }},
		{Header: "STATUS", Content: func(r TestRunStatus) string { return r.Status }},
		{Header: "RESULT", Content: func(r TestRunStatus) string { return r.resultString() }},
		{Header: "CREATED", Content: func(r TestRunStatus) string { return tableTimestamp(r.Created) }},
		{Header: "ENDED", Content: func(r TestRunStatus) string { return tableTimestamp(r.Ended) }},
	}}
}

func tableTimestamp(value string) string {
	if len(value) > 16 {
		return value[:16]
	}
	return cmdio.OrDash(value)
}

func resultStatusString(status int) string {
	switch status {
	case 0:
		return "pending"
	case 1:
		return "passed"
	case 2:
		return "failed"
	default:
		return strconv.Itoa(status)
	}
}

// ---------------------------------------------------------------------------
// envvars commands
// ---------------------------------------------------------------------------

func newEnvVarsCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "env-vars",
		Short:   "Manage k6 Cloud environment variables.",
		Aliases: []string{"envvars", "envvar", "env"},
	}
	cmd.AddCommand(
		newEnvVarsListCommand(loader),
		newEnvVarsCreateCommand(loader),
		newEnvVarsUpdateCommand(loader),
		newEnvVarsDeleteCommand(loader),
	)
	return cmd
}

type envVarsListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *envVarsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, EnvVarTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newEnvVarsListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &envVarsListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List k6 environment variables.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			envVars, err := client.ListEnvVars(ctx)
			if err != nil {
				return err
			}
			envVars = adapter.TruncateSlice(envVars, opts.Limit)
			return opts.IO.Encode(cmd.OutOrStdout(), envVars)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func EnvVarTable() cmdio.Table[EnvVar] {
	return cmdio.Table[EnvVar]{Columns: []cmdio.Column[EnvVar]{
		{Header: "ID", Content: func(e EnvVar) string { return strconv.Itoa(e.ID) }},
		{Header: "NAME", Content: func(e EnvVar) string { return e.Name }},
		{Header: "VALUE", Content: func(e EnvVar) string {
			if r := []rune(e.Value); len(r) > 40 {
				return string(r[:37]) + "..."
			}
			return e.Value
		}},
		{Header: "DESCRIPTION", Content: func(e EnvVar) string { return cmdio.OrDash(e.Description) }},
	}}
}

type envVarsCreateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *envVarsCreateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return fmt.Sprintf("Created env var %q (id=%s)", m.Target.Name, m.Target.ID)
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the env var JSON (use - for stdin)")
}

func newEnvVarsCreateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &envVarsCreateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a k6 environment variable from a file.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			var reader io.Reader
			if opts.File == "-" {
				reader = cmd.InOrStdin()
			} else {
				f, err := os.Open(opts.File)
				if err != nil {
					return fmt.Errorf("failed to open file %s: %w", opts.File, err)
				}
				defer f.Close()
				reader = f
			}

			var ev EnvVar
			codec := format.NewJSONCodec()
			if err := codec.Decode(reader, &ev); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}

			created, err := client.CreateEnvVar(ctx, ev.Name, ev.Value, ev.Description)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("created", cmdio.MutationTarget{
				Kind: "env-var",
				Name: created.Name,
				ID:   strconv.Itoa(created.ID),
			})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type envVarsUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *envVarsUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated env var " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the env var JSON (use - for stdin)")
}

func newEnvVarsUpdateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &envVarsUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a k6 environment variable.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid env var ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			var reader io.Reader
			if opts.File == "-" {
				reader = cmd.InOrStdin()
			} else {
				f, err := os.Open(opts.File)
				if err != nil {
					return fmt.Errorf("failed to open file %s: %w", opts.File, err)
				}
				defer f.Close()
				reader = f
			}

			var ev EnvVar
			codec := format.NewJSONCodec()
			if err := codec.Decode(reader, &ev); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}

			if err := client.UpdateEnvVar(ctx, id, ev.Name, ev.Value, ev.Description); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "env-var", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func newEnvVarsDeleteCommand(loader CloudConfigLoader) *cobra.Command {
	return newDeleteByIDCommand(loader, deleteByIDSpec{
		use:        "delete <id>",
		short:      "Delete a k6 environment variable.",
		idLabel:    "env var",
		operation:  "deleted",
		targetKind: "env-var",
		successText: func(m cmdio.SingleMutation) string {
			return "Deleted env var " + m.Target.ID
		},
		deleteFn: func(ctx context.Context, client API, id int) error {
			return client.DeleteEnvVar(ctx, id)
		},
	})
}

// ---------------------------------------------------------------------------
// auth commands (token moved under auth parent)
// ---------------------------------------------------------------------------

func newAuthCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "k6 authentication commands.",
	}
	cmd.AddCommand(
		newTokenCommand(loader),
		newAuthValidateCommand(loader),
	)
	return cmd
}

func newTokenCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Print the authenticated k6 API token.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			token, err := client.Token(ctx)
			if err != nil {
				return err
			}

			if !terminal.IsPiped() {
				fmt.Fprintln(cmd.ErrOrStderr(), "Warning: printing API token to terminal. Use `gcx k6 auth token | ...` in scripts.")
			}
			fmt.Fprintln(cmd.OutOrStdout(), token)
			return nil
		},
	}
	return cmd
}

// ---------------------------------------------------------------------------
// schedules commands
// ---------------------------------------------------------------------------

func newSchedulesCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "schedules",
		Short:   "Manage k6 Cloud schedules.",
		Aliases: []string{"schedule"},
	}
	cmd.AddCommand(
		newSchedulesListCommand(loader),
		newSchedulesGetCommand(loader),
		newSchedulesCreateCommand(loader),
		newSchedulesUpdateCommand(loader),
		newSchedulesDeleteCommand(loader),
		newSchedulesActivateCommand(loader),
		newSchedulesDeactivateCommand(loader),
	)
	return cmd
}

func ScheduleTable() cmdio.Table[Schedule] {
	return cmdio.Table[Schedule]{Columns: []cmdio.Column[Schedule]{
		{Header: "ID", Content: func(s Schedule) string { return strconv.Itoa(s.ID) }},
		{Header: "LOAD TEST", Content: func(s Schedule) string { return strconv.Itoa(s.LoadTestID) }},
		{Header: "STARTS", Content: func(s Schedule) string { return tableTimestamp(s.Starts) }},
		{Header: "NEXT RUN", Content: func(s Schedule) string {
			if s.NextRun == nil {
				return "-"
			}
			return tableTimestamp(*s.NextRun)
		}},
		{Header: "DEACTIVATED", Content: func(s Schedule) string {
			if s.Deactivated {
				return "yes"
			}
			return "-"
		}},
	}}
}

type schedulesListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *schedulesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, ScheduleTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newSchedulesListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &schedulesListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all k6 schedules.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.Limit < 0 {
				return fmt.Errorf("invalid --limit %d: expected 0 or more", opts.Limit)
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			schedules, err := client.ListSchedules(ctx)
			if err != nil {
				return err
			}
			schedules = adapter.TruncateSlice(schedules, opts.Limit)
			return opts.IO.Encode(cmd.OutOrStdout(), schedules)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type schedulesGetOpts struct {
	IO cmdio.Options
}

func (o *schedulesGetOpts) setup(flags *pflag.FlagSet) {
	o.IO.DefaultFormat("yaml")
	o.IO.BindFlags(flags)
}

func newSchedulesGetCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &schedulesGetOpts{}
	cmd := &cobra.Command{
		Use:   "get <id>",
		Short: "Get a single k6 schedule by ID.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := parsePositiveID(args[0], "schedule")
			if err != nil {
				return err
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			schedule, err := client.GetSchedule(ctx, id)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), schedule)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type schedulesCreateOpts struct {
	IO         cmdio.Options
	LoadTestID int
	File       string
}

func (o *schedulesCreateOpts) setup(flags *pflag.FlagSet) {
	// The human line names both the schedule and its parent load test; the
	// closure reads the parent from the flag-bound opts at render time.
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return fmt.Sprintf("Created schedule %s for load test %d", m.Target.ID, o.LoadTestID)
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.LoadTestID, "load-test-id", 0, "Load test ID (required)")
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the schedule request (JSON/YAML)")
}

func validateScheduleRequest(req ScheduleRequest) error {
	if strings.TrimSpace(req.Starts) == "" {
		return errors.New("schedule starts is required")
	}
	if _, err := time.Parse(time.RFC3339, req.Starts); err != nil {
		return fmt.Errorf("invalid schedule starts %q: expected RFC3339", req.Starts)
	}
	if req.RecurrenceRule != nil && req.Cron != nil {
		return errors.New("schedule must set only one of recurrence_rule or cron")
	}
	if err := validateRecurrenceRule(req.RecurrenceRule); err != nil {
		return err
	}
	if cron := req.Cron; cron != nil {
		if strings.TrimSpace(cron.Schedule) == "" {
			return errors.New("cron schedule is required")
		}
		if strings.TrimSpace(cron.TimeZone) == "" {
			return errors.New("cron time_zone is required")
		}
		if _, err := time.LoadLocation(cron.TimeZone); err != nil {
			return fmt.Errorf("invalid cron time_zone %q", cron.TimeZone)
		}
	}
	return nil
}

func validateRecurrenceRule(recurrence *RecurrenceRule) error {
	if recurrence == nil {
		return nil
	}
	switch recurrence.Frequency {
	case "HOURLY", "DAILY", "WEEKLY", "MONTHLY":
	default:
		return fmt.Errorf("invalid recurrence frequency %q: expected HOURLY, DAILY, WEEKLY, or MONTHLY", recurrence.Frequency)
	}
	if recurrence.Interval < 0 {
		return errors.New("recurrence interval must be 0 or a positive integer")
	}
	if recurrence.Count != nil && *recurrence.Count < 1 {
		return errors.New("recurrence count must be a positive integer")
	}
	if recurrence.Until != nil {
		if _, err := time.Parse(time.RFC3339, *recurrence.Until); err != nil {
			return fmt.Errorf("invalid recurrence until %q: expected RFC3339", *recurrence.Until)
		}
	}
	return validateRecurrenceWeekdays(recurrence.Frequency, recurrence.ByDay)
}

func validateRecurrenceWeekdays(frequency string, weekdays []string) error {
	if len(weekdays) > 0 && frequency != "WEEKLY" {
		return errors.New("recurrence byday is only valid with WEEKLY frequency")
	}
	seen := make(map[string]struct{}, len(weekdays))
	for _, day := range weekdays {
		switch day {
		case "MO", "TU", "WE", "TH", "FR", "SA", "SU":
		default:
			return fmt.Errorf("invalid recurrence weekday %q", day)
		}
		if _, ok := seen[day]; ok {
			return fmt.Errorf("recurrence weekday %q is duplicated", day)
		}
		seen[day] = struct{}{}
	}
	return nil
}

func newSchedulesCreateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &schedulesCreateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a k6 schedule from a file.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.LoadTestID <= 0 {
				return errors.New("--load-test-id must be a positive integer")
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			var req ScheduleRequest
			if err := decodeYAMLOrJSON(data, &req); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}
			if err := validateScheduleRequest(req); err != nil {
				return err
			}

			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			schedule, err := client.CreateSchedule(ctx, opts.LoadTestID, req)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("created", cmdio.MutationTarget{Kind: "schedule", ID: strconv.Itoa(schedule.ID)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type schedulesUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *schedulesUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated schedule " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the schedule request (JSON/YAML)")
}

func newSchedulesUpdateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &schedulesUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update a k6 schedule from a file.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := parsePositiveID(args[0], "schedule")
			if err != nil {
				return err
			}

			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			var req ScheduleRequest
			if err := decodeYAMLOrJSON(data, &req); err != nil {
				return fmt.Errorf("failed to parse input: %w", err)
			}
			if err := validateScheduleRequest(req); err != nil {
				return err
			}

			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			if _, err := client.UpdateScheduleByID(ctx, id, req); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated", cmdio.MutationTarget{Kind: "schedule", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// load-zones commands
// ---------------------------------------------------------------------------

func newLoadZonesCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "load-zones",
		Short:   "Manage k6 private load zones.",
		Aliases: []string{"load-zone", "lz"},
	}
	cmd.AddCommand(
		newLoadZonesListCommand(loader),
		newLoadZonesCreateCommand(loader),
		newLoadZonesDeleteCommand(loader),
		newListAllowedProjectsCommand(loader),
		newUpdateAllowedProjectsCommand(loader),
	)
	return cmd
}

func LoadZoneTable() cmdio.Table[LoadZone] {
	return cmdio.Table[LoadZone]{Columns: []cmdio.Column[LoadZone]{
		{Header: "ID", Content: func(z LoadZone) string { return strconv.Itoa(z.ID) }},
		{Header: "NAME", Content: func(z LoadZone) string { return z.Name }},
		{Header: "k6 LOAD ZONE ID", Content: func(z LoadZone) string { return cmdio.OrDash(z.K6LoadZoneID) }},
	}}
}

type loadZonesListOpts struct {
	IO    cmdio.Options
	Limit int64
}

func (o *loadZonesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, LoadZoneTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newLoadZonesListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &loadZonesListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List all k6 load zones.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			zones, err := client.ListLoadZones(ctx)
			if err != nil {
				return err
			}
			zones = adapter.TruncateSlice(zones, opts.Limit)
			return opts.IO.Encode(cmd.OutOrStdout(), zones)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type loadZonesCreateOpts struct {
	IO         cmdio.Options
	Name       string
	ProviderID string
	CPU        string
	Memory     string
	Image      string
}

func (o *loadZonesCreateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return fmt.Sprintf("Registered load zone %q", m.Target.Name)
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVar(&o.Name, "name", "", "Load zone name (must be unique in your org)")
	flags.StringVar(&o.ProviderID, "provider-id", "", "Provider ID for the load zone")
	flags.StringVar(&o.CPU, "cpu", "2", "CPU limit for load zone pods")
	flags.StringVar(&o.Memory, "memory", "1Gi", "Memory limit for load zone pods")
	flags.StringVar(&o.Image, "image", "grafana/k6:latest", "k6 runner image")
}

func newLoadZonesCreateCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &loadZonesCreateOpts{}
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Register a Private Load Zone.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.Name == "" {
				return errors.New("--name is required")
			}
			if opts.ProviderID == "" {
				return errors.New("--provider-id is required")
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			req := PLZCreateRequest{
				ProviderID:   opts.ProviderID,
				K6LoadZoneID: opts.Name,
				PodTiers:     PLZPodTiers{CPU: opts.CPU, Memory: opts.Memory},
				Config:       PLZConfig{LoadRunnerImage: opts.Image},
			}
			resp, err := client.CreateLoadZone(ctx, req)
			if err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("registered", cmdio.MutationTarget{Kind: "load-zone", Name: resp.Name})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type loadZonesDeleteOpts struct {
	IO cmdio.Options
}

func (o *loadZonesDeleteOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return fmt.Sprintf("Deregistered load zone %q", m.Target.Name)
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
}

func newLoadZonesDeleteCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &loadZonesDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Deregister a Private Load Zone.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			if err := client.DeleteLoadZone(ctx, args[0]); err != nil {
				return err
			}
			result := cmdio.NewSingleMutation("deregistered", cmdio.MutationTarget{Kind: "load-zone", Name: args[0]})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// allowed-projects compounds (under load-zones)
//
// The allowed-projects membership set is addressed by the parent load zone's
// ID and has no identity of its own, so the two commands are operation-subject
// compounds directly under `load-zones` (list-allowed-projects /
// update-allowed-projects) rather than a nested noun group.
// ---------------------------------------------------------------------------

func AllowedProjectTable() cmdio.Table[AllowedProject] {
	return cmdio.Table[AllowedProject]{Columns: []cmdio.Column[AllowedProject]{
		{Header: "ID", Content: func(p AllowedProject) string { return strconv.Itoa(p.ID) }},
		{Header: "NAME", Content: func(p AllowedProject) string { return cmdio.OrDash(p.Name) }},
	}}
}

type allowedProjectsListOpts struct {
	IO cmdio.Options
}

func (o *allowedProjectsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, AllowedProjectTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func newListAllowedProjectsCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &allowedProjectsListOpts{}
	cmd := &cobra.Command{
		Use:   "list-allowed-projects <load-zone-id>",
		Short: "List projects allowed to use a load zone.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid load zone ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			projects, err := client.ListAllowedProjects(ctx, id)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), projects)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type allowedProjectsUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *allowedProjectsUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated allowed projects for load zone " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the complete replacement set of project IDs (JSON array)")
}

func newUpdateAllowedProjectsCommand(loader CloudConfigLoader) *cobra.Command { //nolint:dupl // Structurally similar to newUpdateAllowedLoadZonesCommand but different API calls.
	opts := &allowedProjectsUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update-allowed-projects <load-zone-id>",
		Short: "Replace the set of projects allowed to use a load zone.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid load zone ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			var projectIDs []int
			if err := json.Unmarshal(data, &projectIDs); err != nil {
				return fmt.Errorf("failed to parse project IDs (expected JSON array of ints): %w", err)
			}

			if err := client.UpdateAllowedProjects(ctx, id, projectIDs); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated-allowed-projects", cmdio.MutationTarget{Kind: "load-zone", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// allowed-load-zones compounds (under projects)
//
// The allowed-load-zones membership set is addressed by the parent project's
// ID and has no identity of its own, so the two commands are operation-subject
// compounds directly under `projects` (list-allowed-load-zones /
// update-allowed-load-zones) rather than a nested noun group under
// `load-zones`.
// ---------------------------------------------------------------------------

func AllowedLoadZoneTable() cmdio.Table[AllowedLoadZone] {
	return cmdio.Table[AllowedLoadZone]{Columns: []cmdio.Column[AllowedLoadZone]{
		{Header: "ID", Content: func(z AllowedLoadZone) string { return strconv.Itoa(z.ID) }},
		{Header: "NAME", Content: func(z AllowedLoadZone) string { return cmdio.OrDash(z.Name) }},
	}}
}

type allowedLoadZonesListOpts struct {
	IO cmdio.Options
}

func (o *allowedLoadZonesListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, AllowedLoadZoneTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
}

func newListAllowedLoadZonesCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &allowedLoadZonesListOpts{}
	cmd := &cobra.Command{
		Use:   "list-allowed-load-zones <project-id>",
		Short: "List load zones allowed for a project.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid project ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}
			zones, err := client.ListAllowedLoadZones(ctx, id)
			if err != nil {
				return err
			}
			return opts.IO.Encode(cmd.OutOrStdout(), zones)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type allowedLoadZonesUpdateOpts struct {
	IO   cmdio.Options
	File string
}

func (o *allowedLoadZonesUpdateOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", singleMutationTextCodec(func(m cmdio.SingleMutation) string {
		return "Updated allowed load zones for project " + m.Target.ID
	}))
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.StringVarP(&o.File, "filename", "f", "", "File containing the complete replacement set of load zone IDs (JSON array)")
}

func newUpdateAllowedLoadZonesCommand(loader CloudConfigLoader) *cobra.Command { //nolint:dupl // Structurally similar to newUpdateAllowedProjectsCommand but different API calls.
	opts := &allowedLoadZonesUpdateOpts{}
	cmd := &cobra.Command{
		Use:   "update-allowed-load-zones <project-id>",
		Short: "Replace the set of load zones allowed for a project.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			if opts.File == "" {
				return errors.New("--filename/-f is required")
			}
			ctx := cmd.Context()
			id, err := strconv.Atoi(args[0])
			if err != nil {
				return fmt.Errorf("invalid project ID: %w", err)
			}
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			data, err := readFileOrStdin(cmd, opts.File)
			if err != nil {
				return fmt.Errorf("failed to read file: %w", err)
			}
			var loadZoneIDs []int
			if err := json.Unmarshal(data, &loadZoneIDs); err != nil {
				return fmt.Errorf("failed to parse load zone IDs (expected JSON array of ints): %w", err)
			}

			if err := client.UpdateAllowedLoadZones(ctx, id, loadZoneIDs); err != nil {
				return err
			}

			result := cmdio.NewSingleMutation("updated-allowed-load-zones", cmdio.MutationTarget{Kind: "project", ID: strconv.Itoa(id)})
			return opts.IO.Encode(cmd.OutOrStdout(), result)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// testrun commands
// ---------------------------------------------------------------------------

func newTestrunCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "test-run",
		Short:   "Manage k6 TestRun CRD manifests.",
		Aliases: []string{"testrun"},
	}
	cmd.AddCommand(
		newTestrunEmitCommand(loader),
		newTestrunStatusCommand(loader),
		newTestrunRunsCommand(loader),
	)
	return cmd
}

type testrunEmitOpts struct {
	ProjectID   int
	Namespace   string
	TokenSecret string
	Parallelism int
	ID          int
	EmitSecret  bool
	Apply       bool
}

func (o *testrunEmitOpts) setup(flags *pflag.FlagSet) {
	flags.IntVar(&o.ProjectID, "project-id", 0, "k6 Cloud project ID")
	flags.StringVar(&o.Namespace, "namespace", "k6-tests", "Kubernetes namespace for emitted manifests")
	flags.StringVar(&o.TokenSecret, "token-secret", "grafana-k6-token", "Secret name for the Grafana Cloud token")
	flags.IntVar(&o.Parallelism, "parallelism", 1, "Number of parallel k6 runner pods")
	flags.IntVar(&o.ID, "id", 0, "Load test ID (skip name lookup)")
	flags.BoolVar(&o.EmitSecret, "emit-secret", false, "Include Secret manifest stub in output")
	flags.BoolVar(&o.Apply, "apply", false, "Apply ConfigMap and TestRun manifests via kubectl")
}

func newTestrunEmitCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testrunEmitOpts{}
	cmd := &cobra.Command{
		Use:   "emit [test-name]",
		Short: "Fetch a k6 Cloud test and emit Kubernetes TestRun CRD manifests.",
		Long: `Fetch a k6 Cloud test and emit Kubernetes TestRun CRD manifests.

Note: applying the manifests (--apply) starts a test run that consumes billable
Virtual User Hours (VUh). See ` + docs.PerformanceTestingInvoice + `.`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			testName, err := requireNameOrID(opts.ID, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			test, err := resolveLoadTest(cmd, client, opts.ID, opts.ProjectID, testName)
			if err != nil {
				return err
			}
			script, err := client.GetLoadTestScript(ctx, test.ID)
			if err != nil {
				return err
			}

			manifests, err := testrunK8sManifests(opts.Namespace, opts.TokenSecret, test.Name, script, opts.Parallelism, opts.ProjectID, opts.EmitSecret)
			if err != nil {
				return err
			}
			fmt.Fprint(cmd.OutOrStdout(), manifests)

			if opts.Apply {
				applyManifests, err := testrunK8sManifests(opts.Namespace, opts.TokenSecret, test.Name, script, opts.Parallelism, opts.ProjectID, false)
				if err != nil {
					return err
				}
				kubectl := exec.CommandContext(ctx, "kubectl", "apply", "-f", "-")
				kubectl.Stdin = strings.NewReader(applyManifests)
				kubectl.Stdout = cmd.ErrOrStderr()
				kubectl.Stderr = cmd.ErrOrStderr()
				if err := kubectl.Run(); err != nil {
					return fmt.Errorf("kubectl apply failed: %w", err)
				}
			}
			return nil
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type testrunStatusOpts struct {
	IO        cmdio.Options
	ProjectID int
	ID        int
}

func (o *testrunStatusOpts) setup(flags *pflag.FlagSet) {
	o.IO.RegisterCustomCodec("text", &testRunStatusTextCodec{})
	o.IO.DefaultFormat("text")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.ProjectID, "project-id", 0, "k6 Cloud project ID (required when using name lookup)")
	flags.IntVar(&o.ID, "id", 0, "Load test ID (skip name lookup)")
}

func newTestrunStatusCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testrunStatusOpts{}
	cmd := &cobra.Command{
		Use:   "status [test-name]",
		Short: "Show the most recent test run status for a k6 load test.",
		Long:  "Show the most recent test run status for a k6 load test. Text output uses the current result, then legacy result_status, or - when neither is present. JSON omits absent result and result_status keys.\n\nJSON and YAML retain run configuration, including options.thresholds; threshold expressions are configuration, not evaluated results.",
		Example: `  # Inspect configured run thresholds
  gcx k6 test-run status --id 6 --json id,options.thresholds`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			testName, err := requireNameOrID(opts.ID, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			test, err := resolveLoadTest(cmd, client, opts.ID, opts.ProjectID, testName)
			if err != nil {
				return err
			}
			runs, err := client.ListTestRunsWithLimit(ctx, test.ID, 1)
			if err != nil {
				return err
			}
			if len(runs) == 0 {
				return fmt.Errorf("no test runs found for load test %d", test.ID)
			}

			return opts.IO.Encode(cmd.OutOrStdout(), runs[0])
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func newTestrunRunsCommand(loader CloudConfigLoader) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "runs",
		Short: "Query k6 Cloud test run history.",
	}
	cmd.AddCommand(newTestrunRunsListCommand(loader))
	return cmd
}

type testrunRunsListOpts struct {
	IO        cmdio.Options
	ProjectID int
	ID        int
	Limit     int64
}

func (o *testrunRunsListOpts) setup(flags *pflag.FlagSet) {
	cmdio.RegisterTable(&o.IO, TestRunTable())
	o.IO.DefaultFormat("table")
	o.IO.BindFlags(flags)
	flags.IntVar(&o.ProjectID, "project-id", 0, "k6 Cloud project ID (required when using name lookup)")
	flags.IntVar(&o.ID, "id", 0, "Load test ID (skip name lookup)")
	flags.Int64Var(&o.Limit, "limit", 50, "Maximum number of items to return (0 for all)")
}

func newTestrunRunsListCommand(loader CloudConfigLoader) *cobra.Command {
	opts := &testrunRunsListOpts{}
	cmd := &cobra.Command{
		Use:   "list [test-name]",
		Short: "List all test runs for a k6 load test.",
		Long:  "List all test runs for a k6 load test. Table output uses the current result, then legacy result_status, or - when neither is present. JSON omits absent result and result_status keys.\n\nJSON and YAML retain run configuration, including options.thresholds; threshold expressions are configuration, not evaluated results.",
		Example: `  # Inspect configured run thresholds
  gcx k6 test-run runs list --id 6 --json id,options.thresholds`,
		Args: cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.IO.Validate(); err != nil {
				return err
			}
			testName, err := requireNameOrID(opts.ID, args)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := authenticatedClient(ctx, loader)
			if err != nil {
				return err
			}

			test, err := resolveLoadTest(cmd, client, opts.ID, opts.ProjectID, testName)
			if err != nil {
				return err
			}
			runs, err := client.ListTestRunsWithLimit(ctx, test.ID, int(opts.Limit))
			if err != nil {
				return err
			}
			runs = adapter.TruncateSlice(runs, opts.Limit)
			return opts.IO.Encode(cmd.OutOrStdout(), runs)
		},
	}
	opts.setup(cmd.Flags())
	return cmd
}

// ---------------------------------------------------------------------------
// testrun K8s manifest helpers
// ---------------------------------------------------------------------------

// slugifyK8sName converts a test name to a valid RFC 1123 DNS label for Kubernetes metadata.name.
func slugifyK8sName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	inHyphen := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			inHyphen = false
		} else if !inHyphen {
			b.WriteRune('-')
			inHyphen = true
		}
	}
	result := strings.Trim(b.String(), "-")
	if len(result) > 63 {
		result = strings.TrimRight(result[:63], "-")
	}
	if result == "" {
		// A name with no ASCII letters or digits would otherwise yield an empty
		// metadata.name, which Kubernetes rejects.
		return "k6-test"
	}
	return result
}

// injectCloudOptions appends or injects an options.cloud block into a k6 script so the k6
// Operator routes the run to the correct project.
func injectCloudOptions(script string, projectID int, name string) string {
	if strings.Contains(script, "options.cloud") ||
		(strings.Contains(script, "cloud:") && strings.Contains(script, "projectID:")) {
		return script
	}

	cloudBlock := fmt.Sprintf("  cloud: {\n    projectID: %d,\n    name: %q,\n  },\n", projectID, name)

	re := regexp.MustCompile(`(export\s+(?:const|let)\s+options\s*=\s*\{)`)
	if loc := re.FindStringIndex(script); loc != nil {
		insertAt := loc[1]
		return script[:insertAt] + "\n" + cloudBlock + script[insertAt:]
	}

	return script + fmt.Sprintf("\n\nexport const options = {\n%s};\n", cloudBlock)
}

// serviceAccountPlaceholder stands in for the token in an emitted Secret stub.
const serviceAccountPlaceholder = "<YOUR_GRAFANA_STACK_SERVICE_ACCOUNT_TOKEN>"

// scriptNode encodes a script as a string. yaml.v3's literal block style drops
// a leading line break and can't express a first line that starts with a tab,
// so those scripts are double-quoted instead.
func scriptNode(script string) *yaml.Node {
	node := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: script}
	if strings.HasPrefix(script, "\n") || strings.HasPrefix(script, "\t") {
		node.Style = yaml.DoubleQuotedStyle
	}
	return node
}

// testrunK8sManifests generates Kubernetes YAML for a k6 TestRun and its script ConfigMap.
func testrunK8sManifests(namespace, secretName, testName, script string, parallelism, projectID int, emitSecret bool) (string, error) {
	k8sName := slugifyK8sName(testName)
	// Encode every document rather than templating it: values like "123" or
	// "null" must stay strings, and YAML parsers also break lines on \r,
	// U+0085, U+2028 and U+2029, so templated script content could end the
	// block early and add keys to the ConfigMap. CRLF endings are normalised
	// so ordinary scripts keep the readable block style.
	script = strings.ReplaceAll(script, "\r\n", "\n")
	type metadata struct {
		Name        string            `yaml:"name"`
		Namespace   string            `yaml:"namespace"`
		Annotations map[string]string `yaml:"annotations,omitempty"`
	}
	type configMapRef struct {
		Name string `yaml:"name"`
		File string `yaml:"file"`
	}
	type testRunScript struct {
		ConfigMap configMapRef `yaml:"configMap"`
	}
	type testRunSpec struct {
		Parallelism int           `yaml:"parallelism"`
		Script      testRunScript `yaml:"script"`
		Arguments   string        `yaml:"arguments"`
		Token       string        `yaml:"token"`
	}
	annotations := map[string]string{"k6.io/test-name": testName}
	docs := []any{
		struct {
			APIVersion string                `yaml:"apiVersion"`
			Kind       string                `yaml:"kind"`
			Metadata   metadata              `yaml:"metadata"`
			Data       map[string]*yaml.Node `yaml:"data"`
		}{
			APIVersion: "v1",
			Kind:       "ConfigMap",
			Metadata:   metadata{Name: k8sName + "-script", Namespace: namespace, Annotations: annotations},
			Data:       map[string]*yaml.Node{"test.js": scriptNode(injectCloudOptions(script, projectID, testName))},
		},
		struct {
			APIVersion string      `yaml:"apiVersion"`
			Kind       string      `yaml:"kind"`
			Metadata   metadata    `yaml:"metadata"`
			Spec       testRunSpec `yaml:"spec"`
		}{
			APIVersion: "k6.io/v1alpha1",
			Kind:       "TestRun",
			Metadata:   metadata{Name: k8sName, Namespace: namespace, Annotations: annotations},
			Spec: testRunSpec{
				Parallelism: parallelism,
				Script:      testRunScript{ConfigMap: configMapRef{Name: k8sName + "-script", File: "test.js"}},
				Arguments:   "--out cloud",
				Token:       secretName,
			},
		},
	}
	var result bytes.Buffer
	if emitSecret {
		docs = append([]any{struct {
			APIVersion string            `yaml:"apiVersion"`
			Kind       string            `yaml:"kind"`
			Metadata   metadata          `yaml:"metadata"`
			StringData map[string]string `yaml:"stringData"`
		}{
			APIVersion: "v1",
			Kind:       "Secret",
			Metadata:   metadata{Name: secretName, Namespace: namespace},
			StringData: map[string]string{"token": serviceAccountPlaceholder},
		}}, docs...)
	} else {
		fmt.Fprintf(&result, "# NOTE: ensure Secret %q exists in namespace %q with key \"token\"\n", secretName, namespace)
	}
	for _, doc := range docs {
		result.WriteString("---\n")
		enc := yaml.NewEncoder(&result)
		enc.SetIndent(2)
		err := enc.Encode(doc)
		if err == nil {
			err = enc.Close()
		}
		if err != nil {
			return "", fmt.Errorf("encoding k6 manifests: %w", err)
		}
	}
	return result.String(), nil
}
