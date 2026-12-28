package dashboards_test

// Contract tests for the dashboards create/update/delete migration to the
// pre-GA agent output contract:
//   - default human stdout is byte-identical to the pre-codec prose receipt;
//   - agent mode emits exactly one JSON value (a gcx.mutation document);
//   - explicit -o json/yaml overrides are honored in both modes;
//   - the delete confirmation prompt and "Aborted." note live on stderr,
//     keeping stdout clean for the result document.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fatih/color"
	"github.com/grafana/gcx/internal/agent"
	coredashboards "github.com/grafana/gcx/internal/dashboards"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/dashboards"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/dynamic"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

// fakeMutationClient implements dashboards.DashboardMutationClient without
// real K8s connectivity.
type fakeMutationClient struct {
	createErr error
	updateErr error
	deleteErr error

	// dropLabels makes Create return the object without its labels, like a
	// Grafana that does not keep unknown labels.
	dropLabels bool

	createCalled bool
	createdObj   *unstructured.Unstructured
	updateCalled bool
	deleteCalled bool
	deletedName  string
}

func (f *fakeMutationClient) Create(
	_ context.Context, _ resources.Descriptor, obj *unstructured.Unstructured, _ metav1.CreateOptions,
) (*unstructured.Unstructured, error) {
	f.createCalled = true
	f.createdObj = obj.DeepCopy()
	if f.createErr != nil {
		return nil, f.createErr
	}
	created := obj.DeepCopy()
	if f.dropLabels {
		created.SetLabels(nil)
	}
	created.SetUID("uid-created-123")
	created.SetNamespace("default")
	return created, nil
}

func (f *fakeMutationClient) Update(
	_ context.Context, _ resources.Descriptor, obj *unstructured.Unstructured, _ metav1.UpdateOptions,
) (*unstructured.Unstructured, error) {
	f.updateCalled = true
	if f.updateErr != nil {
		return nil, f.updateErr
	}
	updated := obj.DeepCopy()
	updated.SetUID("uid-updated-456")
	updated.SetNamespace("default")
	return updated, nil
}

func (f *fakeMutationClient) Delete(
	_ context.Context, _ resources.Descriptor, name string, _ metav1.DeleteOptions,
) error {
	f.deleteCalled = true
	f.deletedName = name
	return f.deleteErr
}

// mutationTestDesc returns a minimal Descriptor for dashboard resources.
func mutationTestDesc() resources.Descriptor {
	return resources.Descriptor{
		Kind:     "Dashboard",
		Singular: "dashboard",
		Plural:   "dashboards",
	}
}

// writeTestManifest writes a valid JSON dashboard manifest and returns its path.
func writeTestManifest(t *testing.T) string {
	t.Helper()
	manifest := `{"apiVersion":"dashboard.grafana.app/v1","kind":"Dashboard","metadata":{"name":"my-dash"},"spec":{"title":"Test"}}`
	path := filepath.Join(t.TempDir(), "dashboard.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return path
}

// runMutationCmd executes the given command with args and returns stdout,
// stderr, and the error from Execute.
func runMutationCmd(t *testing.T, cmd *cobra.Command, args []string, stdin string) (string, string, error) {
	t.Helper()

	cmd.SilenceUsage = true
	cmd.SilenceErrors = true

	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetContext(context.Background())
	cmd.SetArgs(args)

	err := cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

// buildCommand constructs one of the three mutation commands with the fake
// client wired in. Agent mode must be pinned BEFORE calling this: the codec
// default is resolved when flags are bound.
func buildCommand(verb string, fc *fakeMutationClient) *cobra.Command {
	desc := mutationTestDesc()
	switch verb {
	case "create":
		return dashboards.NewTestCreateCommand(fc, desc)
	case "update":
		return dashboards.NewTestUpdateCommand(fc, desc)
	case "delete":
		return dashboards.NewTestDeleteCommand(fc, desc)
	}
	panic("unknown verb " + verb)
}

// decodeSingleJSONDoc asserts stdout holds exactly one JSON value (then EOF)
// and returns it as a map.
func decodeSingleJSONDoc(t *testing.T, stdout string) map[string]any {
	t.Helper()

	dec := json.NewDecoder(strings.NewReader(stdout))
	var first map[string]any
	if err := dec.Decode(&first); err != nil {
		t.Fatalf("stdout is not valid JSON: %v\n%s", err, stdout)
	}
	var second any
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout must contain exactly one JSON value, second decode = %v\n%s", err, stdout)
	}
	return first
}

func TestMutationCommands_HumanDefaultByteIdentical(t *testing.T) {
	tests := []struct {
		verb       string
		args       func(manifest string) []string
		wantStdout string
	}{
		{
			verb:       "create",
			args:       func(m string) []string { return []string{"-f", m} },
			wantStdout: "✔ dashboard \"my-dash\" created\n",
		},
		{
			verb:       "update",
			args:       func(m string) []string { return []string{"my-dash", "-f", m} },
			wantStdout: "✔ dashboard \"my-dash\" updated\n",
		},
		{
			verb:       "delete",
			args:       func(string) []string { return []string{"my-dash", "--force"} },
			wantStdout: "✔ dashboard \"my-dash\" deleted\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.verb, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)
			oldNoColor := color.NoColor
			color.NoColor = true
			t.Cleanup(func() { color.NoColor = oldNoColor })

			fc := &fakeMutationClient{}
			cmd := buildCommand(tt.verb, fc)

			stdout, _, err := runMutationCmd(t, cmd, tt.args(writeTestManifest(t)), "")
			if err != nil {
				t.Fatalf("Execute() = %v", err)
			}

			// Byte-identical to the pre-codec cmdio.Success line.
			if stdout != tt.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
		})
	}
}

func TestMutationCommands_AgentModeSingleJSONDoc(t *testing.T) {
	tests := []struct {
		verb        string
		args        func(manifest string) []string
		wantAction  string
		wantChanged bool // whether a "changed": true field must be present
	}{
		{
			verb:        "create",
			args:        func(m string) []string { return []string{"-f", m} },
			wantAction:  "created",
			wantChanged: true,
		},
		{
			verb:       "update",
			args:       func(m string) []string { return []string{"my-dash", "-f", m} },
			wantAction: "updated",
		},
		{
			verb:        "delete",
			args:        func(string) []string { return []string{"my-dash", "--force"} },
			wantAction:  "deleted",
			wantChanged: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.verb, func(t *testing.T) {
			agent.SetFlag(true)
			t.Cleanup(agent.ResetForTesting)

			fc := &fakeMutationClient{}
			cmd := buildCommand(tt.verb, fc)

			stdout, _, err := runMutationCmd(t, cmd, tt.args(writeTestManifest(t)), "")
			if err != nil {
				t.Fatalf("Execute() = %v", err)
			}

			doc := decodeSingleJSONDoc(t, stdout)
			if doc["type"] != "gcx.mutation" {
				t.Errorf("type = %v, want gcx.mutation", doc["type"])
			}
			if doc["schema_version"] != "1" {
				t.Errorf("schema_version = %v, want 1", doc["schema_version"])
			}
			if doc["action"] != tt.wantAction {
				t.Errorf("action = %v, want %s", doc["action"], tt.wantAction)
			}

			target, ok := doc["target"].(map[string]any)
			if !ok {
				t.Fatalf("target = %v, want object", doc["target"])
			}
			if target["name"] != "my-dash" {
				t.Errorf("target.name = %v, want my-dash", target["name"])
			}
			if target["kind"] != "Dashboard" {
				t.Errorf("target.kind = %v, want Dashboard", target["kind"])
			}

			changed, hasChanged := doc["changed"]
			if tt.wantChanged {
				if changed != true {
					t.Errorf("changed = %v, want true", changed)
				}
			} else if hasChanged {
				// Update cannot tell a no-op from a real change; the field
				// must be omitted rather than guessed.
				t.Errorf("changed present (= %v), want omitted", changed)
			}
		})
	}
}

func TestMutationCommands_ExplicitFormatOverride(t *testing.T) {
	tests := []struct {
		name      string
		verb      string
		agentMode bool
		format    string
	}{
		// -o json in human mode wins over the text default.
		{name: "create -o json human", verb: "create", format: "json"},
		{name: "delete -o json human", verb: "delete", format: "json"},
		// -o yaml in agent mode wins over the agents default.
		{name: "update -o yaml agent", verb: "update", agentMode: true, format: "yaml"},
		{name: "delete -o yaml agent", verb: "delete", agentMode: true, format: "yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(tt.agentMode)
			t.Cleanup(agent.ResetForTesting)

			fc := &fakeMutationClient{}
			cmd := buildCommand(tt.verb, fc)

			manifest := writeTestManifest(t)
			args := make([]string, 0, 4)
			switch tt.verb {
			case "create":
				args = append(args, "-f", manifest)
			case "update":
				args = append(args, "my-dash", "-f", manifest)
			case "delete":
				args = append(args, "my-dash", "--force")
			}
			args = append(args, "-o", tt.format)

			stdout, _, err := runMutationCmd(t, cmd, args, "")
			if err != nil {
				t.Fatalf("Execute() = %v", err)
			}

			var doc map[string]any
			switch tt.format {
			case "json":
				doc = decodeSingleJSONDoc(t, stdout)
			case "yaml":
				if err := yaml.Unmarshal([]byte(stdout), &doc); err != nil {
					t.Fatalf("stdout is not valid YAML: %v\n%s", err, stdout)
				}
			}

			if doc["type"] != "gcx.mutation" {
				t.Errorf("type = %v, want gcx.mutation\n%s", doc["type"], stdout)
			}
			if doc["schema_version"] != "1" {
				t.Errorf("schema_version = %v, want 1", doc["schema_version"])
			}
		})
	}
}

func TestDeleteCommand_PromptContract(t *testing.T) {
	tests := []struct {
		name         string
		stdin        string
		wantDeleted  bool
		wantStdout   string // exact stdout
		wantInStderr []string
	}{
		{
			name:         "decline leaves stdout empty",
			stdin:        "n\n",
			wantDeleted:  false,
			wantStdout:   "",
			wantInStderr: []string{`Delete dashboard "my-dash"?`, "Aborted."},
		},
		{
			name:         "confirm prints receipt on stdout only",
			stdin:        "y\n",
			wantDeleted:  true,
			wantStdout:   "✔ dashboard \"my-dash\" deleted\n",
			wantInStderr: []string{`Delete dashboard "my-dash"?`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)
			oldNoColor := color.NoColor
			color.NoColor = true
			t.Cleanup(func() { color.NoColor = oldNoColor })
			// Pin auto-approve off so the prompt actually fires.
			t.Setenv("GCX_AUTO_APPROVE", "false")

			fc := &fakeMutationClient{}
			cmd := buildCommand("delete", fc)

			stdout, stderr, err := runMutationCmd(t, cmd, []string{"my-dash"}, tt.stdin)
			if err != nil {
				t.Fatalf("Execute() = %v", err)
			}

			if fc.deleteCalled != tt.wantDeleted {
				t.Errorf("delete called = %v, want %v", fc.deleteCalled, tt.wantDeleted)
			}
			if stdout != tt.wantStdout {
				t.Errorf("stdout = %q, want %q", stdout, tt.wantStdout)
			}
			for _, want := range tt.wantInStderr {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr = %q, want it to contain %q", stderr, want)
				}
			}
		})
	}
}

func TestDeleteCommand_AgentModeRequiresForce(t *testing.T) {
	agent.SetFlag(true)
	t.Cleanup(agent.ResetForTesting)
	t.Setenv("GCX_AUTO_APPROVE", "false")

	fc := &fakeMutationClient{}
	cmd := buildCommand("delete", fc)

	stdout, _, err := runMutationCmd(t, cmd, []string{"my-dash"}, "")
	if err == nil {
		t.Fatal("Execute() = nil, want agent-mode-requires-force error")
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Errorf("error = %v, want it to mention --force", err)
	}
	if fc.deleteCalled {
		t.Error("delete must not be called without --force in agent mode")
	}
	if stdout != "" {
		t.Errorf("stdout = %q, want empty (error rendering is owned by reportError)", stdout)
	}
}

func TestCreateCommand_GrantsCreatorPermissions(t *testing.T) {
	agent.SetFlag(false)
	t.Cleanup(agent.ResetForTesting)

	fc := &fakeMutationClient{}
	cmd := buildCommand("create", fc)
	if _, _, err := runMutationCmd(t, cmd, []string{"-f", writeTestManifest(t)}, ""); err != nil {
		t.Fatalf("Execute() = %v", err)
	}
	if got := fc.createdObj.GetAnnotations()["grafana.app/grant-permissions"]; got != "default" {
		t.Fatalf("grant-permissions annotation = %q, want %q", got, "default")
	}
}

// writeRawManifest writes manifest to a temp file and returns its path.
func writeRawManifest(t *testing.T, manifest string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dashboard.json")
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	return path
}

// labelledManifest is a dashboard manifest carrying the given
// grafana.app/lifecycle label value.
func labelledManifest(lifecycle string) string {
	return `{"apiVersion":"dashboard.grafana.app/v1","kind":"Dashboard","metadata":{"name":"my-dash","labels":{"grafana.app/lifecycle":"` + lifecycle + `"}},"spec":{"title":"Test"}}`
}

// draftModeIs returns a draft mode override that records whether it ran.
func draftModeIs(mode coredashboards.DraftMode, err error, read *bool) func(context.Context) (coredashboards.DraftMode, error) {
	return func(context.Context) (coredashboards.DraftMode, error) {
		*read = true
		return mode, err
	}
}

func TestCreateCommand_Draft(t *testing.T) {
	const key = "grafana.app/lifecycle"
	tests := []struct {
		name          string
		manifest      func(t *testing.T) string
		draft         bool
		wantLabelSet  bool
		wantSettingRd bool
		wantHint      bool
	}{
		{"no flag sends the manifest as is", writeTestManifest, false, false, false, false},
		{"draft flag labels the dashboard", writeTestManifest, true, true, true, true},
		{"manifest draft label kept without the flag", func(t *testing.T) string { t.Helper(); return writeRawManifest(t, labelledManifest("draft")) }, false, true, false, false},
		{"draft flag with a manifest draft label", func(t *testing.T) string { t.Helper(); return writeRawManifest(t, labelledManifest("draft")) }, true, true, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)

			fc := &fakeMutationClient{}
			args := []string{"-f", tt.manifest(t)}
			if tt.draft {
				args = append(args, "--draft")
			}
			read := false
			cmd := dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeOn, nil, &read))
			stdout, stderr, err := runMutationCmd(t, cmd, args, "")
			if err != nil {
				t.Fatalf("Execute() = %v", err)
			}
			if read != tt.wantSettingRd {
				t.Errorf("draft mode setting read = %v, want %v (only for --draft)", read, tt.wantSettingRd)
			}
			if !strings.Contains(stdout, `dashboard "my-dash" created`) {
				t.Errorf("stdout = %q, want the created receipt", stdout)
			}

			got, ok := fc.createdObj.GetLabels()[key]
			if ok != tt.wantLabelSet || (ok && got != "draft") {
				t.Errorf("lifecycle label = %q (present=%v), want draft present=%v", got, ok, tt.wantLabelSet)
			}
			if gotHint := strings.Contains(stderr, "created as a draft"); gotHint != tt.wantHint {
				t.Errorf("stderr draft hint = %v, want %v (stderr %q)", gotHint, tt.wantHint, stderr)
			}
			if tt.wantHint && !strings.Contains(stderr, "gcx dashboards list --include-drafts") {
				t.Errorf("stderr = %q, want the --include-drafts command", stderr)
			}
			if strings.Contains(stdout, "draft") {
				t.Errorf("stdout = %q, the draft notice belongs on stderr", stdout)
			}
		})
	}
}

// --draft fails before anything is created when draft mode is not on. The
// fake client cannot read the setting, which counts as unavailable.
func TestCreateCommand_DraftNeedsDraftMode(t *testing.T) {
	read := false
	tests := []struct {
		name string
		cmd  func(fc *fakeMutationClient) *cobra.Command
		want string
	}{
		{"draft mode off", func(fc *fakeMutationClient) *cobra.Command {
			return dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeOff, nil, &read))
		}, "Draft mode is off"},
		{"setting forbidden", func(fc *fakeMutationClient) *cobra.Command {
			return dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeUnavailable, fmt.Errorf("%w: forbidden", coredashboards.ErrSettingUnavailable), &read))
		}, "Draft mode is unavailable"},
		{"client cannot read the setting", func(fc *fakeMutationClient) *cobra.Command { return buildCommand("create", fc) }, "Draft mode is unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)

			fc := &fakeMutationClient{}
			_, _, err := runMutationCmd(t, tt.cmd(fc), []string{"-f", writeTestManifest(t), "--draft"}, "")
			var detailed gcxerrors.DetailedError
			if !errors.As(err, &detailed) {
				t.Fatalf("Execute() = %v, want a DetailedError", err)
			}
			if detailed.Summary != tt.want {
				t.Errorf("Summary = %q, want %q", detailed.Summary, tt.want)
			}
			if !strings.Contains(detailed.Details, "Nothing was created") {
				t.Errorf("Details = %q, want it to say nothing was created", detailed.Details)
			}
			if fc.createCalled {
				t.Error("create must not be called when draft mode is not on")
			}
		})
	}
}

// A setting read that failed for another reason (expired login, network,
// 5xx) is not reported as unavailable draft mode: it is wrapped so the CLI
// gives it its own summary, exit code and recovery.
func TestCreateCommand_DraftModeReadFails(t *testing.T) {
	unauthorized := dynamic.ParseStatusError(apierrors.NewUnauthorized("token expired"))
	tests := []struct {
		name       string
		readErr    error
		wantStatus int32
	}{
		{"unauthorized", unauthorized, 401},
		{"network", errors.New("dial tcp: connection refused"), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)

			read := false
			fc := &fakeMutationClient{}
			cmd := dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeUnavailable, tt.readErr, &read))
			_, _, err := runMutationCmd(t, cmd, []string{"-f", writeTestManifest(t), "--draft"}, "")
			if err == nil {
				t.Fatal("Execute() = nil, want the read error")
			}
			if _, ok := errors.AsType[gcxerrors.DetailedError](err); ok {
				t.Errorf("error = %v, must not be a DetailedError so the CLI can classify it", err)
			}
			if !errors.Is(err, tt.readErr) {
				t.Errorf("error = %v, want it to wrap %v", err, tt.readErr)
			}
			if !strings.Contains(err.Error(), "nothing was created") {
				t.Errorf("error = %v, want it to say nothing was created", err)
			}
			if fc.createCalled {
				t.Error("create must not be called when the draft mode read fails")
			}
			if tt.wantStatus != 0 {
				var status apierrors.APIStatus
				if !errors.As(err, &status) || status.Status().Code != tt.wantStatus {
					t.Errorf("error = %v, the %d must stay visible to the CLI's API status handling", err, tt.wantStatus)
				}
			}
		})
	}
}

// The unavailable error names its reason once, as the parent, and an
// unavailable read with no error still gets the unavailable guidance.
func TestCreateCommand_DraftUnavailableReason(t *testing.T) {
	reason := errors.New("404 page not found")
	tests := []struct {
		name       string
		readErr    error
		wantParent string
	}{
		{"with a reason", coredashboards.SettingUnavailable(reason), "404 page not found"},
		{"no reason", nil, coredashboards.ErrSettingUnavailable.Error()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)

			read := false
			cmd := dashboards.NewTestCreateCommandWithDraftMode(&fakeMutationClient{}, mutationTestDesc(), draftModeIs(coredashboards.DraftModeUnavailable, tt.readErr, &read))
			_, _, err := runMutationCmd(t, cmd, []string{"-f", writeTestManifest(t), "--draft"}, "")
			detailed, ok := errors.AsType[gcxerrors.DetailedError](err)
			if !ok {
				t.Fatalf("Execute() = %v, want a DetailedError", err)
			}
			if detailed.Parent == nil || detailed.Parent.Error() != tt.wantParent {
				t.Errorf("Parent = %v, want %q", detailed.Parent, tt.wantParent)
			}
			if strings.Contains(detailed.Details, tt.wantParent) {
				t.Errorf("Details = %q must not repeat the reason", detailed.Details)
			}
			if strings.Contains(err.Error(), "%!") {
				t.Errorf("error = %q has a formatting artifact", err.Error())
			}
		})
	}
}

// A Grafana that drops the label leaves a published dashboard: create warns
// instead of printing the draft hint.
func TestCreateCommand_DraftLabelDropped(t *testing.T) {
	agent.SetFlag(false)
	t.Cleanup(agent.ResetForTesting)

	read := false
	fc := &fakeMutationClient{dropLabels: true}
	cmd := dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeOn, nil, &read))
	_, stderr, err := runMutationCmd(t, cmd, []string{"-f", writeTestManifest(t), "--draft"}, "")
	if err != nil {
		t.Fatalf("Execute() = %v", err)
	}
	if !strings.Contains(stderr, "Grafana did not keep it") {
		t.Errorf("stderr = %q, want the dropped-label warning", stderr)
	}
	if strings.Contains(stderr, "created as a draft") {
		t.Errorf("stderr = %q, the draft hint must not print for a dropped label", stderr)
	}
}

func TestCreateCommand_DraftRejected(t *testing.T) {
	tests := []struct {
		name     string
		manifest string
		want     string
	}{
		{"other lifecycle value", labelledManifest(""), `grafana.app/lifecycle=""`},
		{"not a dashboard", `{"apiVersion":"dashboard.grafana.app/v1","kind":"LibraryPanel","metadata":{"name":"my-panel"},"spec":{}}`, `kind "LibraryPanel"`},
		{"no apiVersion", `{"kind":"Dashboard","metadata":{"name":"my-dash"},"spec":{}}`, `kind "Dashboard" and apiVersion ""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent.SetFlag(false)
			t.Cleanup(agent.ResetForTesting)

			read := false
			fc := &fakeMutationClient{}
			cmd := dashboards.NewTestCreateCommandWithDraftMode(fc, mutationTestDesc(), draftModeIs(coredashboards.DraftModeOn, nil, &read))
			_, _, err := runMutationCmd(t, cmd, []string{"-f", writeRawManifest(t, tt.manifest), "--draft"}, "")
			if err == nil {
				t.Fatal("Execute() = nil, want a --draft usage error")
			}
			for _, want := range []string{"--draft", tt.want} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want it to mention %q", err, want)
				}
			}
			if fc.createCalled {
				t.Error("create must not be called on a usage error")
			}
			if read {
				t.Error("the draft mode setting must not be read on a usage error")
			}
		})
	}
}

func TestCreateCommand_DraftErrorNamesStdin(t *testing.T) {
	agent.SetFlag(false)
	t.Cleanup(agent.ResetForTesting)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	if _, err := w.WriteString(labelledManifest("")); err != nil {
		t.Fatalf("write stdin: %v", err)
	}
	_ = w.Close()
	orig := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = orig; _ = r.Close() })

	_, _, err = runMutationCmd(t, buildCommand("create", &fakeMutationClient{}), []string{"-f", "-", "--draft"}, "")
	if err == nil || !strings.Contains(err.Error(), "apply to stdin") {
		t.Fatalf("Execute() = %v, want the --draft error to name stdin", err)
	}
}
