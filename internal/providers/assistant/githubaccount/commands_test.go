package githubaccount //nolint:testpackage // exercises the unexported link flow with a short poll interval.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/assistant/assistanthttp"
	client "github.com/grafana/gcx/internal/assistant/githubaccount"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const identityRoute = "/api/plugins/grafana-assistant-app/resources/api/v1/github/comment-sessions/identity"

// fakeIdentity serves the identity API. The account becomes linked once
// linkAfter status reads have happened since authorize, as the browser
// completing the link would.
type fakeIdentity struct {
	mu          sync.Mutex
	unavailable bool
	linked      bool
	// gitHosts is an account connected on Git hosts: it reports as linked and
	// survives DELETE, which only removes a link made through this API.
	gitHosts   bool
	authorized bool
	linkAfter  int
	reads      int
	returnPath string
	requests   []string
}

func (f *fakeIdentity) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == identityRoute:
		if f.authorized && !f.linked {
			f.reads++
			f.linked = f.linkAfter > 0 && f.reads >= f.linkAfter
		}
		status := client.Status{Available: !f.unavailable, Linked: f.linked || f.gitHosts}
		if status.Linked {
			status.Identity = &client.Identity{GitHubLogin: "octocat", GitHubUserID: 1}
		}
		writeData(w, status)
	case r.Method == http.MethodPost && r.URL.Path == identityRoute+"/authorize":
		var body struct {
			ReturnPath string `json:"returnPath"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.returnPath = body.ReturnPath
		f.authorized = true
		writeData(w, map[string]string{"authorizationUrl": "https://github.com/login/oauth/authorize?state=s"})
	case r.Method == http.MethodDelete && r.URL.Path == identityRoute:
		f.linked = false
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func writeData(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": v}) //nolint:errchkjson // test fixture
}

func newFake(t *testing.T, fake *fakeIdentity) *client.Client {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	base, err := assistanthttp.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: server.URL}, Namespace: "stacks-12345"})
	require.NoError(t, err)
	return client.NewClient(base)
}

type opener struct{ urls []string }

func (o *opener) open(u string) (bool, error) {
	o.urls = append(o.urls, u)
	return true, nil
}

func newLinker(c *client.Client, o *opener, timeout time.Duration) linker {
	return linker{client: c, out: &bytes.Buffer{}, open: o.open, interval: time.Millisecond, timeout: timeout}
}

func TestLinkWaitsForTheBrowserToCompleteTheLink(t *testing.T) {
	fake := &fakeIdentity{linkAfter: 3}
	c := newFake(t, fake)
	o := &opener{}

	result, err := newLinker(c, o, time.Minute).link(t.Context())
	require.NoError(t, err)

	assert.Equal(t, []string{"https://github.com/login/oauth/authorize?state=s"}, o.urls)
	assert.Equal(t, "/a/grafana-assistant-app/github-link?popup=1", fake.returnPath)
	assert.Equal(t, "linked", result.Action)
	assert.Equal(t, cmdio.MutationTarget{Kind: "github-account", Name: "octocat"}, result.Target)
	require.NotNil(t, result.Changed)
	assert.True(t, *result.Changed)
}

func TestLinkLeavesAnExistingLinkAlone(t *testing.T) {
	fake := &fakeIdentity{linked: true}
	c := newFake(t, fake)
	o := &opener{}

	result, err := newLinker(c, o, time.Minute).link(t.Context())
	require.NoError(t, err)

	assert.Empty(t, o.urls)
	assert.Equal(t, []string{"GET " + identityRoute}, fake.requests)
	require.NotNil(t, result.Changed)
	assert.False(t, *result.Changed)
	assert.Equal(t, "octocat", result.Target.Name)
}

func TestLinkReportsAGitHostsAccountWithoutLinkingAvailable(t *testing.T) {
	c := newFake(t, &fakeIdentity{unavailable: true, gitHosts: true})
	o := &opener{}

	result, err := newLinker(c, o, time.Minute).link(t.Context())
	require.NoError(t, err)
	assert.Empty(t, o.urls)
	assert.Equal(t, "octocat", result.Target.Name)
}

func TestLinkFailsWhenTheStackCannotLink(t *testing.T) {
	c := newFake(t, &fakeIdentity{unavailable: true})
	o := &opener{}

	_, err := newLinker(c, o, time.Minute).link(t.Context())
	require.ErrorIs(t, err, errUnavailable)
	assert.Empty(t, o.urls)
}

func TestLinkTimesOutWhenNoApprovalArrives(t *testing.T) {
	c := newFake(t, &fakeIdentity{})

	_, err := newLinker(c, &opener{}, 20*time.Millisecond).link(t.Context())
	detailed, ok := errors.AsType[*gcxerrors.DetailedError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, "GitHub account was not linked in time", detailed.Summary)
}

func TestServiceAccountContextIsRefusedBeforeAnyRequest(t *testing.T) {
	fake := &fakeIdentity{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	for name, newCmd := range map[string]func(*providers.ConfigLoader) *cobra.Command{
		"link": newLinkCommand, "status": newStatusCommand, "unlink": newUnlinkCommand,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := run(t, newCmd(loaderFor(t, server, "token: test-token")))
			detailed, ok := errors.AsType[*gcxerrors.DetailedError](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, "GitHub account commands need your own Grafana sign-in", detailed.Summary)
			require.NotNil(t, detailed.ExitCode)
			assert.Equal(t, gcxerrors.ExitAuthFailure, *detailed.ExitCode)
			assert.Contains(t, detailed.Suggestions, "Sign in as yourself: gcx login test --oauth")
		})
	}
	assert.Empty(t, fake.requests)
}

func TestStatusText(t *testing.T) {
	tests := []struct {
		name string
		fake *fakeIdentity
		want string
	}{
		{name: "linked", fake: &fakeIdentity{linked: true}, want: "Linked to GitHub as @octocat.\n"},
		{name: "not linked", fake: &fakeIdentity{}, want: "No GitHub account linked. Link one with: gcx assistant github-account link\n"},
		{name: "unavailable", fake: &fakeIdentity{unavailable: true}, want: "GitHub account linking is not available on this stack.\n"},
		{name: "connected on Git hosts without linking available", fake: &fakeIdentity{unavailable: true, gitHosts: true}, want: "Linked to GitHub as @octocat.\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.fake)
			t.Cleanup(server.Close)
			out, err := run(t, newStatusCommand(loaderFor(t, server, basicAuth)))
			require.NoError(t, err)
			assert.Equal(t, tc.want, out)
		})
	}
}

func TestUnlink(t *testing.T) {
	t.Setenv("GCX_AUTO_APPROVE", "")
	tests := []struct {
		name    string
		linked  bool
		wantOut string
	}{
		{name: "linked", linked: true, wantOut: "Unlinked GitHub account @octocat.\n"},
		// A revoked link reads as not linked but must still be removed so a
		// different account can be linked.
		{name: "not linked still clears a stale link", wantOut: "No GitHub account linked.\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeIdentity{linked: tc.linked}
			server := httptest.NewServer(fake)
			t.Cleanup(server.Close)

			out, err := run(t, newUnlinkCommand(loaderFor(t, server, basicAuth)), "--force")
			require.NoError(t, err)
			assert.Equal(t, tc.wantOut, out)
			assert.Contains(t, fake.requests, "DELETE "+identityRoute)
		})
	}
}

func TestUnlinkFailsForAGitHostsAccount(t *testing.T) {
	t.Setenv("GCX_AUTO_APPROVE", "")
	fake := &fakeIdentity{gitHosts: true}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	_, err := run(t, newUnlinkCommand(loaderFor(t, server, basicAuth)), "--force")
	detailed, ok := errors.AsType[*gcxerrors.DetailedError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, "GitHub account @octocat is still linked", detailed.Summary)
}

func TestUnlinkConfirmsEvenWhenNothingIsLinked(t *testing.T) {
	t.Setenv("GCX_AUTO_APPROVE", "")
	fake := &fakeIdentity{}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	_, err := run(t, newUnlinkCommand(loaderFor(t, server, basicAuth)))
	require.Error(t, err)
	assert.NotContains(t, fake.requests, "DELETE "+identityRoute)
}

func TestUnlinkDeclinedKeepsTheLink(t *testing.T) {
	t.Setenv("GCX_AUTO_APPROVE", "")
	fake := &fakeIdentity{linked: true}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)

	cmd := newUnlinkCommand(loaderFor(t, server, basicAuth))
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetIn(strings.NewReader("n\n"))
	cmd.SetArgs(nil)
	err := cmd.ExecuteContext(t.Context())
	detailed, ok := errors.AsType[*gcxerrors.DetailedError](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, "unlink cancelled", detailed.Summary)
	assert.NotContains(t, fake.requests, "DELETE "+identityRoute)
}

const basicAuth = "user: someone\n      password: secret"

func loaderFor(t *testing.T, server *httptest.Server, auth string) *providers.ConfigLoader {
	t.Helper()
	for _, key := range []string{"GRAFANA_SERVER", "GRAFANA_TOKEN", "GRAFANA_USER", "GRAFANA_PASSWORD", "GRAFANA_ORG_ID", "GRAFANA_STACK_ID"} {
		t.Setenv(key, "")
		require.NoError(t, os.Unsetenv(key))
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	contents := fmt.Sprintf(`version: 1
stacks:
  test:
    grafana:
      server: %s
      %s
      stack-id: 12345
contexts:
  test:
    stack: test
current-context: test
`, server.URL, auth)
	require.NoError(t, os.WriteFile(path, []byte(contents), 0o600))
	loader := &providers.ConfigLoader{}
	loader.SetConfigFile(path)
	return loader
}

func run(t *testing.T, cmd *cobra.Command, args ...string) (string, error) {
	t.Helper()
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}
