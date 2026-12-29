package cloudcli_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/cloudcli"
	"github.com/grafana/gcx/internal/gcxerrors"
)

type fakeRunner struct {
	lookErr error
	stdout  []byte
	stderr  []byte
	runErr  error
	gotArgs []string
}

func (f *fakeRunner) LookPath(string) error { return f.lookErr }

func (f *fakeRunner) Run(_ context.Context, _ string, args ...string) ([]byte, []byte, error) {
	f.gotArgs = args
	return f.stdout, f.stderr, f.runErr
}

func TestEnsure_MissingBinaryReturnsActionableError(t *testing.T) {
	tests := []struct {
		name      string
		tool      cloudcli.Tool
		wantLogin string // expected sign-in suggestion; "" means none
	}{
		{"az", cloudcli.New("az", "Azure CLI", "az login", "https://example.com/install"), "Sign in with `az login`, then re-run this command"},
		{"gcloud uses auth login", cloudcli.New("gcloud", "Google Cloud CLI", "gcloud auth login", "https://example.com/install"), "Sign in with `gcloud auth login`, then re-run this command"},
		{"no login command", cloudcli.New("aws", "AWS CLI", "", "https://example.com/install"), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.tool.WithRunner(&fakeRunner{lookErr: errors.New("not found")}).Ensure()
			de, ok := errors.AsType[gcxerrors.DetailedError](err)
			if !ok {
				t.Fatalf("expected DetailedError, got %T (%v)", err, err)
			}
			var gotLogin string
			for _, s := range de.Suggestions {
				if strings.HasPrefix(s, "Sign in with") {
					gotLogin = s
				}
			}
			if gotLogin != tc.wantLogin {
				t.Fatalf("sign-in suggestion = %q, want %q (all: %v)", gotLogin, tc.wantLogin, de.Suggestions)
			}
		})
	}
}

func TestEnsure_PresentBinaryReturnsNil(t *testing.T) {
	tool := cloudcli.New("az", "Azure CLI", "az login", "").WithRunner(&fakeRunner{})
	if err := tool.Ensure(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestRunJSON_DecodesStdout(t *testing.T) {
	tool := cloudcli.New("az", "Azure CLI", "az login", "").
		WithRunner(&fakeRunner{stdout: []byte(`{"id":"abc"}`)})

	var out struct {
		ID string `json:"id"`
	}
	if err := tool.RunJSON(context.Background(), &out, "account", "show"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.ID != "abc" {
		t.Fatalf("got %q, want %q", out.ID, "abc")
	}
}

func TestRunJSON_WrapsRunErrorWithStderr(t *testing.T) {
	tool := cloudcli.New("az", "Azure CLI", "az login", "").
		WithRunner(&fakeRunner{stderr: []byte("AuthorizationFailed"), runErr: errors.New("exit 1")})

	err := tool.RunJSON(context.Background(), nil, "ad", "app", "create")
	if err == nil || !strings.Contains(err.Error(), "AuthorizationFailed") {
		t.Fatalf("expected error carrying stderr, got %v", err)
	}
}

func TestRunJSON_ErrorRedactsSecretArgs(t *testing.T) {
	tool := cloudcli.New("az", "Azure CLI", "az login", "").
		WithRunner(&fakeRunner{stderr: []byte("boom"), runErr: errors.New("exit 1")})

	err := tool.RunJSON(context.Background(), nil,
		"ad", "app", "credential", "reset", "--password", "hunter2", "--display-name=svc")
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error must not leak secret value: %q", err.Error())
	}
	if !strings.Contains(err.Error(), "***") {
		t.Fatalf("expected redacted arg in error, got %q", err.Error())
	}
}

func TestRun_RejectsShortFlagWithoutRunningCLI(t *testing.T) {
	r := &fakeRunner{}
	tool := cloudcli.New("az", "Azure CLI", "az login", "").WithRunner(r)

	_, _, err := tool.Run(context.Background(), "login", "-p", "hunter2")
	if err == nil || !strings.Contains(err.Error(), "-p") {
		t.Fatalf("expected an error naming -p, got %v", err)
	}
	if r.gotArgs != nil {
		t.Fatalf("CLI must not run when a short flag is rejected, ran with %q", r.gotArgs)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("error must not echo the value: %q", err.Error())
	}
}

func TestRun_AllowsOutputShortFlag(t *testing.T) {
	r := &fakeRunner{stdout: []byte(`{}`)}
	tool := cloudcli.New("az", "Azure CLI", "az login", "").WithRunner(r)

	if err := tool.RunJSON(context.Background(), nil, "account", "show", "-o", "json"); err != nil {
		t.Fatalf("-o must be allowed: %v", err)
	}
}

func TestRunJSON_ErrorRedactsTokenAndKeyArgs(t *testing.T) {
	tool := cloudcli.New("az", "Azure CLI", "az login", "").
		WithRunner(&fakeRunner{runErr: errors.New("exit 1")})

	err := tool.RunJSON(context.Background(), nil, "storage", "list", "--account-key", "k3y", "--sas-token=t0k")
	if err == nil {
		t.Fatal("expected error")
	}
	for _, leaked := range []string{"k3y", "t0k"} {
		if strings.Contains(err.Error(), leaked) {
			t.Fatalf("error leaked %q: %q", leaked, err.Error())
		}
	}
}
