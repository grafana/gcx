package accesspolicies_test

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/accesspolicies"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recorded struct {
	Method string
	Path   string
	Query  map[string]string
	Body   map[string]any
}

// fakeGCOM serves responses in order and records each request.
type fakeGCOM struct {
	mu        sync.Mutex
	requests  []recorded
	responses []string
	status    int
}

func newFakeGCOM(t *testing.T, responses ...string) (*fakeGCOM, string) {
	t.Helper()
	f := &fakeGCOM{responses: responses, status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		assert.Equal(t, "Bearer example-token", r.Header.Get("Authorization"))
		rec := recorded{Method: r.Method, Path: r.URL.Path, Query: map[string]string{}}
		for k := range r.URL.Query() {
			rec.Query[k] = r.URL.Query().Get(k)
		}
		if data, _ := io.ReadAll(r.Body); len(data) > 0 {
			assert.NoError(t, json.Unmarshal(data, &rec.Body))
		}
		f.requests = append(f.requests, rec)
		body := "{}"
		if len(f.responses) > 0 {
			body, f.responses = f.responses[0], f.responses[1:]
		}
		w.WriteHeader(f.status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return f, srv.URL
}

func run(t *testing.T, apiURL, stdin string, args ...string) (string, error) {
	t.Helper()
	testutils.SandboxConfigEnv(t)
	return execute(t, apiURL, stdin, args...)
}

// execute runs the command in the current environment; call
// testutils.SandboxConfigEnv first.
func execute(t *testing.T, apiURL, stdin string, args ...string) (string, error) {
	t.Helper()
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfg, []byte("version: 1\ncontexts:\n  default:\n    cloud: example\ncloud:\n  example:\n    token: example-token\n    api-url: "+apiURL+"\ncurrent-context: default\n"), 0600))
	cmd := accesspolicies.NewCommand()
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(append(args, "--config", cfg))
	err := cmd.Execute()
	return out.String(), err
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0600))
	return path
}

func requireUsageError(t *testing.T, err error, contains string) {
	t.Helper()
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, usage.Message, contains)
}

const policyJSON = `{"id":"p1","orgId":"7","name":"my-policy","scopes":["metrics:read"],"realms":[{"type":"stack","identifier":"42"}],"status":"active"}`

func TestList(t *testing.T) {
	fake, url := newFakeGCOM(t, `{"items":[`+policyJSON+`],"metadata":{"pagination":{"nextPage":null}}}`)
	out, err := run(t, url, "", "list", "--region", "us", "--realm-type", "stack", "--realm-identifier", "42", "--status", "active", "--name", "my-policy")
	require.NoError(t, err)
	require.Len(t, fake.requests, 1)
	req := fake.requests[0]
	assert.Equal(t, "GET", req.Method)
	assert.Equal(t, "/api/v1/accesspolicies", req.Path)
	assert.Equal(t, map[string]string{"region": "us", "realmType": "stack", "realmIdentifier": "42", "status": "active", "name": "my-policy", "pageSize": "500"}, req.Query)
	assert.Contains(t, out, "my-policy")
	assert.Contains(t, out, "stack:42")
	assert.Contains(t, out, "metrics:read")
}

func TestListFollowsPageCursor(t *testing.T) {
	fake, url := newFakeGCOM(t,
		`{"items":[`+policyJSON+`],"metadata":{"pagination":{"nextPage":"/v1/accesspolicies?pageCursor=abc&pageSize=500"}}}`,
		`{"items":[`+strings.Replace(policyJSON, "p1", "p2", 1)+`],"metadata":{"pagination":{"nextPage":null}}}`,
	)
	out, err := run(t, url, "", "list", "--region", "us", "--limit", "0", "-o", "json")
	require.NoError(t, err)
	require.Len(t, fake.requests, 2)
	assert.NotContains(t, fake.requests[0].Query, "pageCursor")
	assert.Equal(t, "abc", fake.requests[1].Query["pageCursor"])
	assert.Equal(t, "us", fake.requests[1].Query["region"])
	var result struct {
		Items    []map[string]any `json:"items"`
		ListMeta map[string]any   `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Len(t, result.Items, 2)
	assert.Nil(t, result.ListMeta)
}

func TestListDisclosesTruncation(t *testing.T) {
	fake, url := newFakeGCOM(t,
		`{"items":[`+policyJSON+`,`+policyJSON+`],"metadata":{"pagination":{"nextPage":"/v1/accesspolicies?pageCursor=abc"}}}`,
	)
	out, err := run(t, url, "", "list", "--region", "us", "--limit", "1", "-o", "json")
	require.NoError(t, err)
	assert.Len(t, fake.requests, 1, "a page holding more than --limit policies ends paging")
	var result struct {
		Items    []map[string]any `json:"items"`
		ListMeta struct {
			Truncated bool `json:"truncated"`
			Returned  int  `json:"returned"`
		} `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Len(t, result.Items, 1)
	assert.True(t, result.ListMeta.Truncated)
	assert.Equal(t, 1, result.ListMeta.Returned)
}

func TestListReportsTotalWhenEveryPageWasRead(t *testing.T) {
	_, url := newFakeGCOM(t, `{"items":[`+policyJSON+`,`+policyJSON+`],"metadata":{"pagination":{"nextPage":null}}}`)
	out, err := run(t, url, "", "list", "--region", "us", "--limit", "1", "-o", "json")
	require.NoError(t, err)
	var result struct {
		Items    []map[string]any `json:"items"`
		ListMeta struct {
			Truncated bool `json:"truncated"`
			Total     *int `json:"total"`
		} `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Len(t, result.Items, 1)
	assert.True(t, result.ListMeta.Truncated)
	require.NotNil(t, result.ListMeta.Total)
	assert.Equal(t, 2, *result.ListMeta.Total)
}

func TestListFieldSelectionExample(t *testing.T) {
	_, url := newFakeGCOM(t, `{"items":[`+policyJSON+`],"metadata":{"pagination":{"nextPage":null}}}`)
	out, err := run(t, url, "", "list", "--region", "us", "--json", "id,name")
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":[{"id":"p1","name":"my-policy"}]}`, out)
}

func TestListEmptyIsArray(t *testing.T) {
	_, url := newFakeGCOM(t, `{"items":[],"metadata":{"pagination":{"nextPage":null}}}`)
	out, err := run(t, url, "", "list", "--region", "us", "-o", "json")
	require.NoError(t, err)
	assert.JSONEq(t, `{"items":[]}`, out)
}

func TestListRejectsInvalidInput(t *testing.T) {
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"missing region":          {[]string{"list"}, "--region must not be empty"},
		"blank region":            {[]string{"list", "--region", " "}, "--region must not be empty"},
		"identifier without type": {[]string{"list", "--region", "us", "--realm-identifier", "1"}, "requires --realm-type"},
		"bad realm type":          {[]string{"list", "--region", "us", "--realm-type", "team"}, `invalid --realm-type "team"`},
		"bad status":              {[]string{"list", "--region", "us", "--status", "on"}, `invalid --status "on"`},
		"explicit empty name":     {[]string{"list", "--region", "us", "--name", ""}, "--name must not be empty"},
		"extra argument":          {[]string{"list", "--region", "us", "extra"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			fake, url := newFakeGCOM(t)
			_, err := run(t, url, "", tc.args...)
			require.Error(t, err)
			if tc.want != "" {
				requireUsageError(t, err, tc.want)
			}
			assert.Empty(t, fake.requests)
		})
	}
}

func TestGet(t *testing.T) {
	fake, url := newFakeGCOM(t, policyJSON)
	out, err := run(t, url, "", "get", "p1", "--region", "eu")
	require.NoError(t, err)
	require.Len(t, fake.requests, 1)
	assert.Equal(t, "/api/v1/accesspolicies/p1", fake.requests[0].Path)
	assert.Equal(t, map[string]string{"region": "eu"}, fake.requests[0].Query)
	assert.Contains(t, out, "name: my-policy")
	assert.Contains(t, out, "- metrics:read")
}

func TestOrgResolvesToOrgID(t *testing.T) {
	fake, url := newFakeGCOM(t, `[{"id":12345,"login":"other-org","role":"Admin"},{"id":7,"login":"my-org","role":"Admin"}]`, policyJSON)
	_, err := run(t, url, "", "get", "p1", "--region", "eu", "--org", "my-org")
	require.NoError(t, err)
	require.Len(t, fake.requests, 2)
	assert.Equal(t, "/api/oauth2/user/orgs", fake.requests[0].Path)
	assert.Equal(t, "/api/v1/accesspolicies/p1", fake.requests[1].Path)
	assert.Equal(t, map[string]string{"region": "eu", "orgId": "7"}, fake.requests[1].Query)
}

func TestOrgRejected(t *testing.T) {
	for name, tc := range map[string]struct {
		orgs, want string
	}{
		"not a member":        {`[{"id":12345,"login":"other-org","role":"Admin"}]`, `not a member of organisation "my-org"`},
		"access policy token": {`null`, "--org needs a sign-in with gcx cloud login"},
	} {
		t.Run(name, func(t *testing.T) {
			fake, url := newFakeGCOM(t, tc.orgs)
			_, err := run(t, url, "", "get", "p1", "--region", "eu", "--org", "my-org")
			requireUsageError(t, err, tc.want)
			require.Len(t, fake.requests, 1)
		})
	}
}

func TestOrgLookupFailures(t *testing.T) {
	t.Run("missing id", func(t *testing.T) {
		fake, url := newFakeGCOM(t, `[{"login":"my-org","role":"Admin"}]`)
		_, err := run(t, url, "", "get", "p1", "--region", "eu", "--org", "my-org")
		require.ErrorContains(t, err, `returned "my-org" without an ID`)
		require.Len(t, fake.requests, 1)
	})
	t.Run("unauthorised", func(t *testing.T) {
		fake, url := newFakeGCOM(t, `{}`)
		fake.status = http.StatusUnauthorized
		_, err := run(t, url, "", "get", "p1", "--region", "eu", "--org", "my-org")
		// The cloud orgs error converter keys on this prefix.
		require.ErrorContains(t, err, "failed to list cloud organisations: ")
		var httpErr *cloud.GCOMHTTPError
		require.ErrorAs(t, err, &httpErr)
		require.Len(t, fake.requests, 1)
	})
	t.Run("explicit empty org", func(t *testing.T) {
		fake, url := newFakeGCOM(t)
		_, err := run(t, url, "", "get", "p1", "--region", "eu", "--org", "")
		requireUsageError(t, err, "--org must not be empty")
		assert.Empty(t, fake.requests)
	})
}

func TestMissingPolicyFileIsNotAUsageError(t *testing.T) {
	fake, url := newFakeGCOM(t)
	_, err := run(t, url, "", "create", "-f", filepath.Join(t.TempDir(), "missing.yaml"), "--region", "us")
	require.ErrorIs(t, err, fs.ErrNotExist)
	var usage *gcxerrors.UsageError
	assert.NotErrorAs(t, err, &usage)
	assert.Empty(t, fake.requests)
}

func TestCreateSendsOnlyWritableFields(t *testing.T) {
	fake, url := newFakeGCOM(t, policyJSON)
	file := writeFile(t, `id: ignored
orgId: "7"
name: my-policy
createdAt: "2026-01-01T00:00:00Z"
scopes: [metrics:read]
realms:
  - type: stack
    identifier: "42"
    labelPolicies:
      - selector: '{env="prod"}'
conditions:
  allowedSubnets: [10.0.0.0/8]
`)
	out, err := run(t, url, "", "create", "-f", file, "--region", "us", "-o", "json")
	require.NoError(t, err)
	require.Len(t, fake.requests, 1)
	req := fake.requests[0]
	assert.Equal(t, "POST", req.Method)
	assert.Equal(t, "/api/v1/accesspolicies", req.Path)
	assert.Equal(t, map[string]string{"region": "us"}, req.Query)
	assert.Equal(t, map[string]any{
		"name":   "my-policy",
		"scopes": []any{"metrics:read"},
		"realms": []any{map[string]any{
			"type": "stack", "identifier": "42",
			"labelPolicies": []any{map[string]any{"selector": `{env="prod"}`}},
		}},
		"conditions": map[string]any{"allowedSubnets": []any{"10.0.0.0/8"}},
	}, req.Body)
	var result struct {
		Action  string `json:"action"`
		Changed bool   `json:"changed"`
		Target  struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"target"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "created", result.Action)
	assert.True(t, result.Changed)
	assert.Equal(t, "AccessPolicy", result.Target.Kind)
	assert.Equal(t, "p1", result.Target.ID)
	assert.Equal(t, "my-policy", result.Target.Name)
}

func TestCreateDryRunSendsNothing(t *testing.T) {
	fake, url := newFakeGCOM(t)
	file := writeFile(t, "name: my-policy\nscopes: [metrics:read]\nrealms: [{type: org, identifier: \"7\"}]\n")
	out, err := run(t, url, "", "create", "-f", file, "--region", "us", "--dry-run", "-o", "json")
	require.NoError(t, err)
	assert.Empty(t, fake.requests)
	assert.Contains(t, out, `"dry_run": true`)
}

func TestCreateRejectsInvalidPolicy(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want string
	}{
		"bad name":       {"name: My Policy\nscopes: [a]\nrealms: [{type: org, identifier: \"1\"}]\n", `invalid policy name "My Policy"`},
		"no scopes":      {"name: p\nrealms: [{type: org, identifier: \"1\"}]\n", "policy has no scopes"},
		"no realms":      {"name: p\nscopes: [a]\n", "policy has no realms"},
		"bad realm type": {"name: p\nscopes: [a]\nrealms: [{type: team, identifier: \"1\"}]\n", `realms[0] has invalid type "team"`},
		"no identifier":  {"name: p\nscopes: [a]\nrealms: [{type: stack}]\n", "realms[0] has no identifier"},
		"status":         {"name: p\nscopes: [a]\nrealms: [{type: org, identifier: \"1\"}]\nstatus: inactive\n", "status cannot be set on create"},
	} {
		t.Run(name, func(t *testing.T) {
			fake, url := newFakeGCOM(t)
			_, err := run(t, url, "", "create", "-f", writeFile(t, tc.file), "--region", "us")
			requireUsageError(t, err, tc.want)
			assert.Empty(t, fake.requests)
		})
	}
}

func TestUpdateReplacesConditions(t *testing.T) {
	fake, url := newFakeGCOM(t, policyJSON)
	file := writeFile(t, policyJSON)
	_, err := run(t, url, "", "update", "p1", "-f", file, "--region", "us")
	require.NoError(t, err)
	require.Len(t, fake.requests, 1)
	req := fake.requests[0]
	assert.Equal(t, "POST", req.Method)
	assert.Equal(t, "/api/v1/accesspolicies/p1", req.Path)
	assert.Equal(t, map[string]any{
		"scopes":     []any{"metrics:read"},
		"realms":     []any{map[string]any{"type": "stack", "identifier": "42"}},
		"conditions": map[string]any{},
		"status":     "active",
	}, req.Body, "name, id and orgId are not sent; omitted conditions are cleared")
}

func TestUpdateRejectsUnknownKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		file, field string
	}{
		"label policy typo":   {"scopes: [a]\nrealms: [{type: stack, identifier: \"1\", labelPolicy: [{selector: '{env=\"prod\"}'}]}]\n", "labelPolicy"},
		"allowed subnet typo": {"scopes: [a]\nrealms: [{type: stack, identifier: \"1\"}]\nconditions: {allowedSubnet: [10.0.0.0/8]}\n", "allowedSubnet"},
	} {
		t.Run(name, func(t *testing.T) {
			fake, url := newFakeGCOM(t)
			_, err := run(t, url, "", "update", "p1", "-f", writeFile(t, tc.file), "--region", "us", "--dry-run")
			requireUsageError(t, err, `unknown field "`+tc.field+`"`)
			assert.Empty(t, fake.requests)
		})
	}
}

func TestGetOutputRoundTripsIntoUpdate(t *testing.T) {
	full := `{"id":"p1","orgId":"7","name":"my-policy","displayName":"My policy","scopes":["metrics:read"],` +
		`"realms":[{"type":"stack","identifier":"42","labelPolicies":[{"selector":"{env=\"prod\"}"}]}],` +
		`"conditions":{"allowedSubnets":["10.0.0.0/8"]},"status":"active","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T00:00:00Z"}`
	_, url := newFakeGCOM(t, full)
	out, err := run(t, url, "", "get", "p1", "--region", "us")
	require.NoError(t, err)
	_, err = run(t, url, "", "update", "p1", "-f", writeFile(t, out), "--region", "us", "--dry-run")
	require.NoError(t, err)
}

func TestUpdateDryRunDoesNotReportFileName(t *testing.T) {
	fake, url := newFakeGCOM(t)
	file := writeFile(t, strings.Replace(policyJSON, `"id":"p1",`, "", 1))
	out, err := run(t, url, "", "update", "other", "-f", file, "--region", "us", "--dry-run", "-o", "json")
	require.NoError(t, err)
	assert.Empty(t, fake.requests)
	assert.NotContains(t, out, "my-policy")
}

func TestUpdateRejectsMismatchedID(t *testing.T) {
	fake, url := newFakeGCOM(t)
	_, err := run(t, url, "", "update", "other", "-f", writeFile(t, policyJSON), "--region", "us")
	requireUsageError(t, err, `the file is for access policy "p1", not "other"`)
	assert.Empty(t, fake.requests)
}

func TestDelete(t *testing.T) {
	t.Run("force", func(t *testing.T) {
		fake, url := newFakeGCOM(t, "")
		fake.status = http.StatusNoContent
		out, err := run(t, url, "", "delete", "p1", "--region", "us", "--force", "-o", "json")
		require.NoError(t, err)
		require.Len(t, fake.requests, 1)
		assert.Equal(t, "DELETE", fake.requests[0].Method)
		assert.Equal(t, "/api/v1/accesspolicies/p1", fake.requests[0].Path)
		assert.Contains(t, out, `"action": "deleted"`)
	})
	t.Run("declined", func(t *testing.T) {
		fake, url := newFakeGCOM(t)
		_, err := run(t, url, "n\n", "delete", "p1", "--region", "us")
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, gcxerrors.ExitCancelled, *detailed.ExitCode)
		assert.Empty(t, fake.requests)
	})
	t.Run("agent mode requires force", func(t *testing.T) {
		testutils.SandboxConfigEnv(t)
		testutils.SetAgentMode(t, true)
		t.Setenv("GCX_AUTO_APPROVE", "")
		fake, url := newFakeGCOM(t)
		_, err := execute(t, url, "y\n", "delete", "p1", "--region", "us")
		require.ErrorIs(t, err, providers.ErrAgentModeRequiresForce)
		assert.Empty(t, fake.requests)
	})
	t.Run("dry run", func(t *testing.T) {
		fake, url := newFakeGCOM(t)
		_, err := run(t, url, "", "delete", "p1", "--region", "us", "--dry-run")
		require.NoError(t, err)
		assert.Empty(t, fake.requests)
	})
}
