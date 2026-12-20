package gcp_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

// fakeGCP answers the Google Cloud APIs that onboarding calls.
type fakeGCP struct {
	mu       sync.Mutex
	projects []string
	denyKeys bool
	// saLacks lists permissions the new service account does not hold.
	saLacks map[string]bool
	// deletedKeys holds the paths of revoked keys.
	deletedKeys []string
	calls       []string
	policy      map[string]map[string]any
}

func (f *fakeGCP) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	auth := r.Header.Get("Authorization")
	if auth == "Bearer sa-token" && !strings.HasSuffix(r.URL.Path, ":testIamPermissions") {
		http.Error(w, "the service account may only test permissions", http.StatusForbidden)
		return
	}
	if auth != "Bearer test-token" && auth != "Bearer sa-token" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	path := r.URL.Path
	switch {
	case strings.HasSuffix(path, "/v3/projects:search"):
		var ps []map[string]string
		for _, p := range f.projects {
			ps = append(ps, map[string]string{"projectId": p, "state": "ACTIVE"})
		}
		writeJSON(w, map[string]any{"projects": ps})
	case strings.HasSuffix(path, ":testIamPermissions"):
		var in struct {
			Permissions []string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		granted := []string{}
		for _, p := range in.Permissions {
			if auth == "Bearer sa-token" && f.saLacks[p] {
				continue
			}
			granted = append(granted, p)
		}
		writeJSON(w, map[string]any{"permissions": granted})
	case strings.HasSuffix(path, ":batchEnable"):
		writeJSON(w, map[string]any{"name": "operations/op1", "done": true})
	case strings.HasSuffix(path, "/serviceAccounts") && r.Method == http.MethodPost:
		_, _ = w.Write([]byte(`{}`))
	case strings.HasSuffix(path, ":getIamPolicy"):
		proj := strings.TrimSuffix(strings.TrimPrefix(path, "/v3/projects/"), ":getIamPolicy")
		p, ok := f.policy[proj]
		if !ok {
			p = map[string]any{"etag": "abc"}
		}
		writeJSON(w, p)
	case strings.HasSuffix(path, ":setIamPolicy"):
		proj := strings.TrimSuffix(strings.TrimPrefix(path, "/v3/projects/"), ":setIamPolicy")
		var in struct {
			Policy map[string]any `json:"policy"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if f.policy == nil {
			f.policy = map[string]map[string]any{}
		}
		f.policy[proj] = in.Policy
		_, _ = w.Write([]byte(`{}`))
	case r.Method == http.MethodDelete && strings.Contains(path, "/keys/"):
		f.deletedKeys = append(f.deletedKeys, path)
		_, _ = w.Write([]byte(`{}`))
	case strings.HasSuffix(path, "/keys"):
		if f.denyKeys {
			http.Error(w, "constraints/iam.disableServiceAccountKeyCreation", http.StatusForbidden)
			return
		}
		key := `{"client_email":"gcx-grafana@x.iam.gserviceaccount.com","private_key":"-----PLACEHOLDER-----"}`
		writeJSON(w, map[string]string{
			"name":           strings.TrimSuffix(strings.TrimPrefix(path, "/v1/"), "/keys") + "/keys/key1",
			"privateKeyData": base64.StdEncoding.EncodeToString([]byte(key)),
		})
	default:
		http.NotFound(w, r)
	}
}

type fakeGrafana struct {
	existing []gcp.ExistingDatasource
	// failCreateAt makes the Nth Create call (1-based) fail. Zero never fails.
	failCreateAt int
	createCalls  int
	created      []gcp.DatasourceSpec
	// onCreate runs after each successful Create, to simulate an interrupt.
	onCreate func()
	// onFail runs when a Create call fails, to simulate an interrupt.
	onFail func()
	health string
}

func (g *fakeGrafana) List(context.Context) ([]gcp.ExistingDatasource, error) { return g.existing, nil }

func (g *fakeGrafana) Create(_ context.Context, s gcp.DatasourceSpec) (string, error) {
	g.createCalls++
	if g.createCalls == g.failCreateAt {
		if g.onFail != nil {
			g.onFail()
		}
		return "", errors.New("grafana unavailable")
	}
	g.created = append(g.created, s)
	if g.onCreate != nil {
		g.onCreate()
	}
	return "uid-" + s.Name, nil
}

func (g *fakeGrafana) Health(context.Context, string) (string, string, error) {
	if g.health == "" {
		return "OK", "", nil
	}
	return g.health, "bad credentials", nil
}

func newDeps(t *testing.T, f *fakeGCP, g *fakeGrafana, confirm bool) (gcp.Deps, *bytes.Buffer) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	out := &bytes.Buffer{}
	run := healthyRunner()
	run.outputs["gcloud auth print-access-token"] = "test-token\n"
	return gcp.Deps{
		Runner:  run,
		HTTP:    srv.Client(),
		Grafana: g,
		Out:     out,
		Tokens:  fixedToken("sa-token"),
		Approve: testGate(confirm, out).Approve,
		URLs:    &gcp.URLs{ResourceManager: srv.URL, ServiceUsage: srv.URL, IAM: srv.URL},
		NoWait:  true,
	}, out
}

func TestRunHappyPath(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-b", "example-proj-a"}}
	g := &fakeGrafana{}
	deps, out := newDeps(t, f, g, true)

	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	outcome, res := sum.Outcome, sum.Result
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if outcome != gcp.OutcomeApplied || res.Failed() != 0 {
		t.Fatalf("outcome %s, failed %d\n%s", outcome, res.Failed(), out)
	}
	if len(g.created) != 4 {
		t.Fatalf("created %d datasources, want 4 (monitoring and BigQuery for 2 projects)", len(g.created))
	}
	types := map[string]int{}
	for _, c := range g.created {
		types[c.Type]++
		if c.JSONData["authenticationType"] != "jwt" || c.Secure["privateKey"] == "" {
			t.Errorf("datasource %q missing jwt auth or key", c.Name)
		}
	}
	if types[gcp.TypeMonitoring] != 2 || types[gcp.TypeBigQuery] != 2 {
		t.Errorf("unexpected types %v", types)
	}
	for _, p := range []string{"example-proj-a", "example-proj-b"} {
		bindings, _ := f.policy[p]["bindings"].([]any)
		if len(bindings) != 3 {
			t.Errorf("%s: %d bindings, want 3", p, len(bindings))
		}
	}
	text := out.String()
	for _, want := range []string{"Plan: 2 projects, 2 service accounts, 4 datasources", "billed to example-proj-a", "Next steps: none"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "PLACEHOLDER") || strings.Contains(text, "test-token") {
		t.Errorf("output leaks a credential:\n%s", text)
	}
}

func TestRunDryRunChangesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{}
	deps, _ := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{DryRun: true}, deps)
	outcome := sum.Outcome
	if err != nil || outcome != gcp.OutcomeDryRun {
		t.Fatalf("outcome %s err %v", outcome, err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "batchEnable") || strings.Contains(c, "setIamPolicy") || strings.HasSuffix(c, "/keys") {
			t.Errorf("dry run made a change: %s", c)
		}
	}
	if len(g.created) != 0 {
		t.Error("dry run created datasources")
	}
}

func TestRunDeclinedChangesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{}
	deps, out := newDeps(t, f, g, false)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	outcome := sum.Outcome
	if err != nil || outcome != gcp.OutcomeDeclined {
		t.Fatalf("outcome %s err %v", outcome, err)
	}
	if len(g.created) != 0 || !strings.Contains(out.String(), "Nothing was changed") {
		t.Errorf("declined run changed something or did not say so:\n%s", out)
	}
}

func TestRunSkipsAlreadyOnboardedProject(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a", "example-proj-b"}}
	email := "gcx-grafana@example-proj-a.iam.gserviceaccount.com"
	g := &fakeGrafana{existing: []gcp.ExistingDatasource{
		{UID: "u1", Type: gcp.TypeMonitoring, Identity: email},
		{UID: "u2", Type: gcp.TypeBigQuery, Identity: email},
	}}
	deps, out := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	res := sum.Result
	if err != nil {
		t.Fatal(err)
	}
	if len(g.created) != 2 {
		t.Fatalf("created %d, want 2 (only project b)", len(g.created))
	}
	if res.Projects[0].Status != gcp.ProjectExists || res.Projects[1].Status != gcp.ProjectCreated {
		t.Errorf("statuses: %+v", res.Projects)
	}
	if !strings.Contains(out.String(), "already onboarded") {
		t.Errorf("output should mention the skipped project:\n%s", out)
	}
	for _, c := range f.calls {
		if strings.HasSuffix(c, "/keys") && strings.Contains(c, "/projects/example-proj-a/") {
			t.Errorf("a key was created for the already onboarded project: %s", c)
		}
	}
}

func TestRunKeyCreationBlockedIsReported(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}, denyKeys: true}
	g := &fakeGrafana{}
	deps, out := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	res := sum.Result
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed() != 1 || res.Projects[0].Step != "create key" {
		t.Fatalf("expected a key failure, got %+v", res.Projects)
	}
	if len(g.created) != 0 {
		t.Error("no datasource should be created without a key")
	}
	if !strings.Contains(out.String(), "iam.disableServiceAccountKeyCreation") {
		t.Errorf("next step should name the policy:\n%s", out)
	}
}

func TestRunRevokesKeyWhenNoDatasourceCouldBeCreated(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{failCreateAt: 1}
	deps, out := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Result.Failed() != 1 {
		t.Fatalf("expected one failed project, got %+v", sum.Result.Projects)
	}
	if len(f.deletedKeys) != 1 || !strings.HasSuffix(f.deletedKeys[0], "/keys/key1") {
		t.Errorf("the unused key should be revoked, deleted: %v", f.deletedKeys)
	}
	if strings.Contains(out.String(), "Revoke key") {
		t.Errorf("a revoked key needs no manual step:\n%s", out)
	}
}

func TestRunKeepsKeyUsedByAnExistingDatasource(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{failCreateAt: 2}
	deps, _ := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Result.Failed() != 1 || len(g.created) != 1 {
		t.Fatalf("expected one created datasource and one failed project, got %d, %+v", len(g.created), sum.Result.Projects)
	}
	if len(f.deletedKeys) != 0 {
		t.Errorf("the key is in use and must be kept, deleted: %v", f.deletedKeys)
	}
}

func TestRunUnhealthyDatasourceBecomesNextStep(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{health: "ERROR"}
	deps, out := newDeps(t, f, g, true)
	if _, err := gcp.Run(context.Background(), gcp.Options{}, deps); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "is not healthy") {
		t.Errorf("expected an unhealthy next step:\n%s", out)
	}
}

func TestBuildPlanSkipsUnusableIDs(t *testing.T) {
	t.Parallel()
	plan, skipped := gcp.BuildPlan("person@example.com", []string{"example-proj-a", "legacy:project", "My Project"})
	if len(plan.Accounts) != 1 || len(skipped) != 2 {
		t.Fatalf("accounts %d skipped %v", len(plan.Accounts), skipped)
	}
	if err := plan.Validate(); err != nil {
		t.Fatalf("built plan must validate: %v", err)
	}
}

func TestRunPreflightFailureStopsBeforeChanges(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	g := &fakeGrafana{}
	deps, out := newDeps(t, f, g, true)
	deps.Runner = func() gcp.Runner {
		r := healthyRunner()
		r.outputs["gcloud auth print-access-token"] = "test-token\n"
		r.outputs["gcloud resource-manager org-policies describe"] = "booleanPolicy:\n  enforced: true\n"
		return r
	}()
	_, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	if _, ok := errors.AsType[*gcp.PreflightError](err); !ok {
		t.Fatalf("expected a PreflightError, got %v", err)
	}
	if len(g.created) != 0 {
		t.Error("nothing may be created when preflight fails")
	}
	for _, c := range f.calls {
		if strings.Contains(c, "batchEnable") || strings.Contains(c, "setIamPolicy") {
			t.Errorf("made a change after a failed preflight: %s", c)
		}
	}
	if !strings.Contains(out.String(), "gcloud iam service-accounts create gcx-grafana --project=example-proj-a") {
		t.Errorf("expected the administrator commands:\n%s", out)
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	_, _ = w.Write(b)
}

type fixedToken string

func (f fixedToken) Token(context.Context, []byte) (string, error) { return string(f), nil }

func TestRunCreatesOnlyReachableServices(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}, saLacks: map[string]bool{"bigquery.jobs.create": true}}
	g := &fakeGrafana{}
	deps, out := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.created) != 1 || g.created[0].Type != gcp.TypeMonitoring {
		t.Fatalf("only the Cloud Monitoring datasource should be created, got %+v", g.created)
	}
	if sum.Result.Failed() != 0 || len(f.deletedKeys) != 0 {
		t.Errorf("a partly reachable project keeps its key (failed %d, deleted %v)", sum.Result.Failed(), f.deletedKeys)
	}
	if !strings.Contains(out.String(), "bigquery.jobs.create") {
		t.Errorf("next steps should name the missing permission:\n%s", out)
	}
}

func TestRunRevokesKeyAndCreatesNothingWhenNothingIsReachable(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}, saLacks: map[string]bool{
		"monitoring.timeSeries.list": true, "bigquery.jobs.create": true, "bigquery.tables.getData": true,
	}}
	g := &fakeGrafana{}
	deps, _ := newDeps(t, f, g, true)
	sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Result.Failed() != 1 || sum.Result.Projects[0].Step != "verify key" {
		t.Fatalf("expected a verify failure, got %+v", sum.Result.Projects)
	}
	if len(g.created) != 0 || len(f.deletedKeys) != 1 {
		t.Errorf("nothing should be created and the key revoked (created %d, deleted %v)", len(g.created), f.deletedKeys)
	}
}

func TestAPIErrorBodiesAreRedacted(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"bad","private_key":"fake-private-value"}`, http.StatusBadRequest)
	}))
	t.Cleanup(srv.Close)
	api := gcp.NewAPI(srv.Client(), "test-token")
	api.URLs = gcp.URLs{ResourceManager: srv.URL, ServiceUsage: srv.URL, IAM: srv.URL}
	_, err := api.ListProjects(context.Background())
	if err == nil || strings.Contains(err.Error(), "fake-private-value") || !strings.Contains(err.Error(), "bad") {
		t.Errorf("error should keep the reason and drop the secret, got %v", err)
	}
}

func TestRunStopsStartingProjectsAfterAnInterrupt(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a", "example-proj-b"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := &fakeGrafana{onCreate: cancel}
	deps, out := newDeps(t, f, g, true)

	sum, err := gcp.Run(ctx, gcp.Options{}, deps)
	if err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if len(sum.Result.Projects) != 2 {
		t.Fatalf("want a result for every project, got %+v", sum.Result.Projects)
	}
	second := sum.Result.Projects[1]
	if second.Status != gcp.ProjectFailed || second.Step != "not started" {
		t.Fatalf("second project should be reported as not started, got %+v", second)
	}
	if !strings.Contains(out.String(), "Run the command again to onboard example-proj-b") {
		t.Errorf("next step missing:\n%s", out)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "example-proj-b") && strings.Contains(c, "serviceAccounts") {
			t.Errorf("the second project must not be touched: %s", c)
		}
	}
}

func TestRunRevokesUnusedKeyEvenAfterAnInterrupt(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := &fakeGrafana{failCreateAt: 1, onFail: cancel}
	deps, out := newDeps(t, f, g, true)

	if _, err := gcp.Run(ctx, gcp.Options{}, deps); err != nil {
		t.Fatalf("Run: %v\n%s", err, out)
	}
	if len(f.deletedKeys) != 1 {
		t.Errorf("the unused key must be revoked despite the interrupt, deleted: %v", f.deletedKeys)
	}
}

func TestRunStopsBeforeAnyChangeWhenDiscoveryFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		setup   func(*fakeGCP, fakeRunner)
		wantErr string
	}{
		{
			name:    "no access token",
			setup:   func(_ *fakeGCP, r fakeRunner) { r.outputs["gcloud auth print-access-token"] = "\n" },
			wantErr: "gcloud auth login",
		},
		{
			name:    "no visible projects",
			setup:   func(f *fakeGCP, _ fakeRunner) { f.projects = nil },
			wantErr: "no usable projects",
		},
		{
			name:    "listing rejected",
			setup:   func(_ *fakeGCP, r fakeRunner) { r.outputs["gcloud auth print-access-token"] = "other-token\n" },
			wantErr: "listing projects",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeGCP{projects: []string{"example-proj-a"}}
			g := &fakeGrafana{}
			deps, _ := newDeps(t, f, g, true)
			runner, ok := deps.Runner.(fakeRunner)
			if !ok {
				t.Fatalf("the test runner is %T, want fakeRunner", deps.Runner)
			}
			tt.setup(f, runner)
			_, err := gcp.Run(context.Background(), gcp.Options{}, deps)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tt.wantErr)
			}
			if g.createCalls != 0 || len(f.deletedKeys) != 0 {
				t.Errorf("nothing may change after a discovery failure")
			}
			for _, c := range f.calls {
				if strings.Contains(c, ":setIamPolicy") || strings.HasSuffix(c, "/keys") || strings.Contains(c, ":batchEnable") {
					t.Errorf("unexpected change call %q", c)
				}
			}
		})
	}
}

func TestApplyWithoutApprovalCreatesNothing(t *testing.T) {
	t.Parallel()
	f := &fakeGCP{projects: []string{"example-proj-a"}}
	srv := httptest.NewServer(http.HandlerFunc(f.handler))
	t.Cleanup(srv.Close)
	api := gcp.NewAPI(srv.Client(), "test-token")
	api.URLs = gcp.URLs{ResourceManager: srv.URL, ServiceUsage: srv.URL, IAM: srv.URL}
	plan, _ := gcp.BuildPlan("person@example.com", []string{"example-proj-a"})

	var zero flow.Approval // never asked: must not be enough to create anything
	res := gcp.Apply(context.Background(), zero, api, fixedToken("sa-token"), &fakeGrafana{}, plan, nil)
	if res.Failed() != 1 || res.Projects[0].Step != "approval" {
		t.Fatalf("an unapproved apply must fail at the approval step: %+v", res.Projects)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/keys") || strings.Contains(c, "serviceAccounts") || strings.Contains(c, ":batchEnable") || strings.Contains(c, "setIamPolicy") {
			t.Errorf("no change or credential may be created without approval, saw %s", c)
		}
	}
}

func TestRunLargePlanNeedsTheExactCount(t *testing.T) {
	t.Parallel()
	projects := []string{"example-proj-a", "example-proj-b", "example-proj-c"}
	tests := []struct {
		name       string
		gate       flow.Gate
		wantOutput string
		wantApply  bool
	}{
		{name: "yes alone is not enough above the threshold", gate: flow.Gate{Bypass: forceBypass, Threshold: 2}, wantOutput: "--confirm-count 3"},
		{name: "the exact count approves", gate: flow.Gate{Bypass: forceBypass, Threshold: 2, ConfirmCount: 3}, wantApply: true},
		{name: "a wrong count does not", gate: flow.Gate{Bypass: forceBypass, Threshold: 2, ConfirmCount: 2}, wantOutput: "--confirm-count 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakeGCP{projects: projects}
			g := &fakeGrafana{}
			deps, out := newDeps(t, f, g, true)
			gate := tt.gate
			gate.In, gate.Out, gate.Prompt = bufio.NewReader(strings.NewReader("")), out, func(string) (bool, error) { return false, nil }
			deps.Approve = gate.Approve
			sum, err := gcp.Run(context.Background(), gcp.Options{}, deps)
			if err != nil {
				t.Fatal(err)
			}
			if (sum.Outcome == gcp.OutcomeApplied) != tt.wantApply {
				t.Fatalf("outcome %s, want applied=%v\n%s", sum.Outcome, tt.wantApply, out)
			}
			if !tt.wantApply {
				if len(g.created) != 0 || !strings.Contains(out.String(), tt.wantOutput) || !strings.Contains(out.String(), "Nothing was changed") {
					t.Errorf("a declined large plan must change nothing and say how to proceed:\n%s", out)
				}
			}
		})
	}
}

// testGate returns a gate that approves with --force and otherwise declines,
// the way a person answering "n" would.
func testGate(force bool, out io.Writer) flow.Gate {
	return flow.Gate{
		Bypass: func() (bool, error) { return force, nil },
		Prompt: func(string) (bool, error) { return false, nil },
		In:     bufio.NewReader(strings.NewReader("")),
		Out:    out,
	}
}

func forceBypass() (bool, error) { return true, nil }
