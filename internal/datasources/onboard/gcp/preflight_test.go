package gcp_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

type fakeRunner struct {
	// outputs maps a command line to its stdout; errs maps it to an error.
	outputs map[string]string
	errs    map[string]error
}

func (f fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	for prefix, err := range f.errs {
		if strings.HasPrefix(line, prefix) {
			return nil, err
		}
	}
	for prefix, out := range f.outputs {
		if strings.HasPrefix(line, prefix) {
			return []byte(out), nil
		}
	}
	return nil, nil
}

type fakeTester struct {
	missing map[string]bool
	err     error
}

func (f fakeTester) TestPermissions(_ context.Context, _ gcp.Scope, perms []string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	var out []string
	for _, p := range perms {
		if !f.missing[p] {
			out = append(out, p)
		}
	}
	return out, nil
}

func healthyRunner() fakeRunner {
	return fakeRunner{outputs: map[string]string{
		"gcloud auth list": "person@example.com\n",
		"gcloud resource-manager org-policies describe": "booleanPolicy: {}\n",
	}}
}

func statusOf(rep gcp.Report, id string) gcp.Status {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c.Status
		}
	}
	return ""
}

func TestPreflightReady(t *testing.T) {
	t.Parallel()
	rep, err := gcp.Preflight(context.Background(), healthyRunner(), fakeTester{}, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ready() {
		t.Fatalf("expected ready, got %+v", rep.Checks)
	}
	if rep.Account != "person@example.com" {
		t.Errorf("account = %q", rep.Account)
	}
}

func TestPreflightGcloudMissingSkipsRest(t *testing.T) {
	t.Parallel()
	run := fakeRunner{errs: map[string]error{"gcloud version": errors.New("not found")}}
	rep, err := gcp.Preflight(context.Background(), run, fakeTester{}, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ready() || statusOf(rep, gcp.CheckGcloud) != gcp.StatusFail {
		t.Fatalf("expected gcloud failure, got %+v", rep.Checks)
	}
	for _, id := range []string{gcp.CheckAccount, gcp.CheckProject, gcp.CheckPermissions, gcp.CheckKeyPolicy} {
		if statusOf(rep, id) != gcp.StatusSkip {
			t.Errorf("%s should be skipped", id)
		}
	}
}

func TestPreflightNoActiveAccount(t *testing.T) {
	t.Parallel()
	rep, err := gcp.Preflight(context.Background(), fakeRunner{}, fakeTester{}, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if statusOf(rep, gcp.CheckAccount) != gcp.StatusFail || rep.Ready() {
		t.Fatalf("expected account failure, got %+v", rep.Checks)
	}
}

func TestPreflightMissingPermissions(t *testing.T) {
	t.Parallel()
	tester := fakeTester{missing: map[string]bool{"resourcemanager.folders.setIamPolicy": true}}
	rep, err := gcp.Preflight(context.Background(), healthyRunner(), tester, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ready() || statusOf(rep, gcp.CheckPermissions) != gcp.StatusFail {
		t.Fatalf("expected permissions failure, got %+v", rep.Checks)
	}
	for _, c := range rep.Checks {
		if c.ID == gcp.CheckPermissions && !strings.Contains(c.Detail, "resourcemanager.folders.setIamPolicy on folder 123456789") {
			t.Errorf("detail should name the permission and scope, got %q", c.Detail)
		}
	}
}

func TestPreflightKeyPolicyBlocksKeys(t *testing.T) {
	t.Parallel()
	run := healthyRunner()
	run.outputs["gcloud resource-manager org-policies describe"] = "booleanPolicy:\n  enforced: true\n"
	rep, err := gcp.Preflight(context.Background(), run, fakeTester{}, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ready() || statusOf(rep, gcp.CheckKeyPolicy) != gcp.StatusFail {
		t.Fatalf("expected key policy failure, got %+v", rep.Checks)
	}
}

func TestPreflightUnreadablePolicyIsOnlyAWarning(t *testing.T) {
	t.Parallel()
	run := healthyRunner()
	run.errs = map[string]error{"gcloud resource-manager org-policies describe": errors.New("denied")}
	rep, err := gcp.Preflight(context.Background(), run, fakeTester{}, validPlan())
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ready() || statusOf(rep, gcp.CheckKeyPolicy) != gcp.StatusWarn {
		t.Fatalf("expected a warning and ready, got %+v", rep.Checks)
	}
}

func TestPreflightRefusesInvalidPlan(t *testing.T) {
	t.Parallel()
	if _, err := gcp.Preflight(context.Background(), healthyRunner(), fakeTester{}, gcp.Plan{}); err == nil {
		t.Fatal("expected an error for an invalid plan")
	}
}
