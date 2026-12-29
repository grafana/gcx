package investigations_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/internal/assistant/investigations"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/grafana-app-sdk/logging"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const callbacksPath = "/api/plugins/grafana-assistant-app/resources/api/v1/settings/investigations/callbacks"

const (
	testSecret = "s3cret-signing-value"
	testToken  = "tok3n-bearer-value"
)

type recordedRequest struct {
	Method string
	Path   string
	Body   map[string]any
}

// fakeCallbacks serves the callback settings routes from memory and records
// every request.
type fakeCallbacks struct {
	mu        sync.Mutex
	callbacks []investigations.InvestigationCallback
	requests  []recordedRequest
	test      investigations.CallbackTestResult
	status    int // when set, every route answers with this status
	// noSourceLabels plays an Assistant from before source label rules: it
	// ignores sourceLabels in requests and leaves them out of responses.
	noSourceLabels bool
}

// out is cb as the server returns it: the current API always sends
// sourceLabels, {} when there are none; an older one never does.
func (f *fakeCallbacks) out(cb investigations.InvestigationCallback) investigations.InvestigationCallback {
	switch {
	case f.noSourceLabels:
		cb.SourceLabels = nil
	case cb.SourceLabels == nil:
		cb.SourceLabels = map[string][]string{}
	}
	return cb
}

// sourceLabels reads a request's sourceLabels; ok is false when it has none.
func sourceLabels(body map[string]any) (map[string][]string, bool) {
	raw, ok := body["sourceLabels"].(map[string]any)
	if !ok {
		return nil, false
	}
	rules := map[string][]string{}
	for name, values := range raw {
		list, _ := values.([]any)
		for _, v := range list {
			value, _ := v.(string)
			rules[name] = append(rules[name], value)
		}
	}
	return rules, true
}

func (f *fakeCallbacks) recorded(method, suffix string) []recordedRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []recordedRequest
	for _, r := range f.requests {
		if r.Method == method && r.Path == callbacksPath+suffix {
			out = append(out, r)
		}
	}
	return out
}

func (f *fakeCallbacks) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &body)
	}
	f.requests = append(f.requests, recordedRequest{Method: r.Method, Path: r.URL.Path, Body: body})
	if f.status != 0 {
		w.WriteHeader(f.status)
		_, _ = w.Write([]byte(`{"message":"investigation callbacks are not enabled for this stack"}`))
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, callbacksPath)
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		list := make([]investigations.InvestigationCallback, 0, len(f.callbacks))
		for _, cb := range f.callbacks {
			list = append(list, f.out(cb))
		}
		writeJSON(w, map[string]any{"data": investigations.CallbackList{Callbacks: list, Limit: 10}})
	case rest == "" && r.Method == http.MethodPost:
		name, _ := body["name"].(string)
		enabled, _ := body["enabled"].(bool)
		cb := investigations.InvestigationCallback{ID: "new-id", Name: name, Enabled: enabled, URLDisplay: "https://hooks.example.com/…"}
		if rules, ok := sourceLabels(body); ok && !f.noSourceLabels {
			cb.SourceLabels = rules
		}
		f.callbacks = append(f.callbacks, cb)
		writeJSON(w, map[string]any{"data": f.out(cb)})
	case rest == "/test":
		writeJSON(w, map[string]any{"data": f.test})
	case rest == "/preview":
		writeJSON(w, map[string]any{"data": investigations.CallbackPreview{Count: 3, Incomplete: true, Recent: []investigations.CallbackPreviewMatch{{ID: "inv-9", Title: "CPU alert"}}}})
	case strings.HasSuffix(rest, "/enabled") && r.Method == http.MethodPut:
		id := strings.TrimSuffix(strings.TrimPrefix(rest, "/"), "/enabled")
		for i := range f.callbacks {
			if f.callbacks[i].ID == id {
				enabled, _ := body["enabled"].(bool)
				f.callbacks[i].Enabled = enabled
				writeJSON(w, map[string]any{"data": f.out(f.callbacks[i])})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodPut:
		id := strings.TrimPrefix(rest, "/")
		for i := range f.callbacks {
			if f.callbacks[i].ID == id {
				if rules, ok := sourceLabels(body); ok && !f.noSourceLabels {
					f.callbacks[i].SourceLabels = rules
				}
				writeJSON(w, map[string]any{"data": f.out(f.callbacks[i])})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.Method == http.MethodDelete:
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func seededCallbacks() *fakeCallbacks {
	return &fakeCallbacks{callbacks: []investigations.InvestigationCallback{
		{
			ID: "cb-1", Name: "Pager bridge", Enabled: false, Sources: []string{"alert", "incident"},
			SourceLabels: map[string][]string{"team": {"payments", "checkout"}},
			Notify:       "everyFinish", IncludeSummary: false, URLDisplay: "https://hooks.example.com/…",
			SecureFields: investigations.CallbackSecureFields{URL: true, SigningSecret: true, Authorization: true},
		},
		{ID: "cb-2", Name: "Audit", Enabled: true, Sources: []string{"api"}, Notify: "firstCompletion", IncludeSummary: true},
	}}
}

func runWithStdin(t *testing.T, handler http.Handler, stdin string, args ...string) (string, string, error) {
	t.Helper()
	cmd := investigations.Commands(newGetLoader(t, handler))
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

// runWithPayloadLog runs the command as --insecure-log-http-payload -vvv would
// and returns the debug log.
func runWithPayloadLog(t *testing.T, handler http.Handler, stdin string, args ...string) (string, error) {
	t.Helper()
	var log bytes.Buffer
	level := new(slog.LevelVar)
	level.Set(slog.LevelDebug)
	logger := logging.NewSLogLogger(logs.NewHandler(&log, &logs.Options{Level: level}))
	ctx := httputils.WithPayloadLogging(logging.Context(t.Context(), logger), true)

	cmd := investigations.Commands(newGetLoader(t, handler))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(ctx)
	return log.String(), err
}

func writeTempFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "value.txt")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestCallbacksList(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()

	out, _, err := runWithStdin(t, fake, "", "callbacks", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "Pager bridge")
	assert.Contains(t, out, "alert,incident")

	out, _, err = runWithStdin(t, fake, "", "callbacks", "list", "-o", "json")
	require.NoError(t, err)
	var got investigations.CallbackList
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Len(t, got.Callbacks, 2)
	assert.Equal(t, 10, got.Limit)
}

func TestCallbacksUnavailable(t *testing.T) {
	setAgentMode(t, false)
	fake := &fakeCallbacks{status: http.StatusNotFound}

	_, _, err := runWithStdin(t, fake, "", "callbacks", "list")
	var detailed gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, "Investigation completion callbacks are not available", detailed.Summary)
	statusErr, ok := errors.AsType[*gcxerrors.HTTPStatusError](err)
	require.True(t, ok, "the 404 stays in the chain")
	assert.Equal(t, http.StatusNotFound, statusErr.Status)
}

func TestCallbacksCreate_ReadsSecretsWithoutPrintingThem(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()
	t.Setenv("TEST_CALLBACK_TOKEN", testToken+"\n")
	secretFile := writeTempFile(t, testSecret+"\n")

	out, stderr, err := runWithStdin(t, fake, "",
		"callbacks", "create", "--name", "CI", "--source", "API,alert,api",
		"--url", "https://hooks.example.com/assistant",
		"--signing-secret-file", secretFile, "--bearer-token-env", "TEST_CALLBACK_TOKEN", "-o", "json")
	require.NoError(t, err)

	reqs := fake.recorded(http.MethodPost, "")
	require.Len(t, reqs, 1)
	body := reqs[0].Body
	assert.Equal(t, "CI", body["name"])
	assert.Equal(t, []any{"api", "alert"}, body["sources"], "sources are lowercased and deduplicated")
	assert.Equal(t, true, body["enabled"])
	assert.Equal(t, true, body["includeSummary"])
	assert.NotContains(t, body, "notify", "the server picks the default mode")
	assert.Equal(t, "https://hooks.example.com/assistant", body["url"])
	assert.Equal(t, testSecret, body["signingSecret"], "trailing newline is trimmed")
	assert.Equal(t, testToken, body["authorization"])

	for _, stream := range []string{out, stderr} {
		assert.NotContains(t, stream, testSecret)
		assert.NotContains(t, stream, testToken)
	}
	var result map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "gcx.mutation", result["type"])
	assert.Equal(t, "created", result["action"])
}

func TestCallbacksCreate_SecretFromStdin(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()

	_, _, err := runWithStdin(t, fake, testSecret+"\n",
		"callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a",
		"--signing-secret-file", "-", "--enabled=false", "--notify", "everyfinish")
	require.NoError(t, err)
	body := fake.recorded(http.MethodPost, "")[0].Body
	assert.Equal(t, testSecret, body["signingSecret"])
	assert.Equal(t, false, body["enabled"])
	assert.Equal(t, "everyFinish", body["notify"])
	assert.NotContains(t, body, "authorization")
}

func TestCallbacksCreate_ErrorsDoNotQuoteSecretFlagArguments(t *testing.T) {
	setAgentMode(t, false)
	// A mistyped --bearer-token-env "$TOKEN" or --signing-secret-file "$SECRET"
	// passes the secret itself as the name.
	for _, flag := range []string{"--bearer-token-env", "--signing-secret-file"} {
		t.Run(flag, func(t *testing.T) {
			fake := seededCallbacks()
			_, stderr, err := runWithStdin(t, fake, "",
				"callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a",
				flag, testToken)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), testToken)
			assert.NotContains(t, stderr, testToken)
			assert.Contains(t, err.Error(), flag)
			assert.Empty(t, fake.recorded(http.MethodPost, ""), "nothing is sent")
		})
	}
}

// lostResponse reads each POST to path, counts it, and resets the
// connection, as a response lost after the server acted. A reset, unlike a
// clean close, is what gcx's retry transport treats as transient.
func lostResponse(t *testing.T, path string, posts *atomic.Int32) http.Handler {
	t.Helper()
	fake := seededCallbacks()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, path) {
			fake.ServeHTTP(w, r)
			return
		}
		posts.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("response writer cannot hijack")
			return
		}
		conn, _, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetLinger(0)
		}
		_ = conn.Close()
	})
}

func TestCallbacks_WritesNotRetriedAfterLostResponse(t *testing.T) {
	setAgentMode(t, false)
	t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")
	tests := []struct {
		name, path string
		args       []string
		want       string
	}{
		{"create", "/settings/investigations/callbacks", []string{"callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a"}, "may have been created"},
		{"test", "/settings/investigations/callbacks/test", []string{"callbacks", "test", "--url", "https://hooks.example.com/a"}, "test investigation callback"},
		{"investigation with a callback", "/api/v2/investigations", []string{"create", "--instruction", "x", "--callback-url", "https://hooks.example.com/a"}, "may have been started"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			_, _, err := runWithStdin(t, lostResponse(t, tc.path, &posts), "", tc.args...)
			require.Error(t, err)
			assert.Equal(t, int32(1), posts.Load(), "a retry could save a second callback, send a second delivery or start a second investigation")
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestCallbacksCreate_UnusableAnswerMayHaveSaved(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name  string
		write func(http.ResponseWriter)
	}{
		{"gateway timeout", func(w http.ResponseWriter) { w.WriteHeader(http.StatusGatewayTimeout) }},
		{"no callback ID", func(w http.ResponseWriter) { writeJSON(w, map[string]any{"data": map[string]any{}}) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				tc.write(w)
			})
			out, _, err := runWithStdin(t, handler, "",
				"callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a")
			require.Error(t, err)
			assert.Contains(t, err.Error(), "may have been created")
			assert.NotContains(t, out, "created")
		})
	}
}

func TestCallbacksCreate_RefusesSecretFromTerminal(t *testing.T) {
	setAgentMode(t, false)
	t.Cleanup(investigations.SetStdinIsTerminal(func(io.Reader) bool { return true }))
	fake := seededCallbacks()

	_, _, err := runWithStdin(t, fake, testSecret+"\n",
		"callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a",
		"--signing-secret-file", "-")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a terminal")
	assert.Contains(t, err.Error(), "--signing-secret-env")
	assert.Empty(t, fake.recorded(http.MethodPost, ""), "nothing is sent")
}

func TestCallbacksCreate_RejectsBadInputBeforeSending(t *testing.T) {
	setAgentMode(t, false)
	empty := writeTempFile(t, "\n")
	t.Setenv("GCX_TEST_OVERSIZED_SECRET", strings.Repeat("a", investigations.MaxSecretInputBytes+1))
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no inline secret flag", []string{"--signing-secret", testSecret}, "unknown flag: --signing-secret"},
		{"missing url", []string{}, "--url"},
		{"two sources for one value", []string{"--url", "https://a.example.com", "--bearer-token-file", "-", "--bearer-token-env", "X"}, "use only one of"},
		{"two values from stdin", []string{"--url-file", "-", "--signing-secret-file", "-"}, "only one value can be read from standard input"},
		{"empty secret", []string{"--url", "https://a.example.com", "--signing-secret-file", empty}, "signing secret is empty"},
		{"oversized secret from env", []string{"--url", "https://a.example.com", "--signing-secret-env", "GCX_TEST_OVERSIZED_SECRET"}, "signing secret exceeds"},
		{"unknown source", []string{"--url", "https://a.example.com", "--source", "user"}, "invalid --source"},
		{"bad notify", []string{"--url", "https://a.example.com", "--notify", "always"}, "invalid --notify"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := seededCallbacks()
			args := []string{"callbacks", "create", "--name", "CI"}
			if !strings.Contains(strings.Join(tc.args, " "), "--source") {
				args = append(args, "--source", "api")
			}
			_, _, err := runWithStdin(t, fake, "", append(args, tc.args...)...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.NotContains(t, err.Error(), testSecret)
			assert.Empty(t, fake.recorded(http.MethodPost, ""), "nothing is sent")
		})
	}
}

func TestCallbacksUpdate_KeepsUnsetSettings(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()

	_, _, err := runWithStdin(t, fake, "",
		"callbacks", "update", "Pager bridge", "--source", "watcher", "--clear-bearer-token")
	require.NoError(t, err)

	reqs := fake.recorded(http.MethodPut, "/cb-1")
	require.Len(t, reqs, 1)
	body := reqs[0].Body
	assert.Equal(t, "Pager bridge", body["name"])
	assert.Equal(t, false, body["enabled"], "a disabled callback must stay disabled; the API reads an omitted enabled as true")
	assert.Equal(t, false, body["includeSummary"], "the API reads an omitted includeSummary as true")
	assert.Equal(t, "everyFinish", body["notify"])
	assert.Equal(t, []any{"watcher"}, body["sources"])
	require.Contains(t, body, "authorization")
	assert.Empty(t, body["authorization"], "--clear-bearer-token sends an empty string")
	assert.NotContains(t, body, "signingSecret", "an unset secret keeps the saved one")
	assert.NotContains(t, body, "url", "an unset URL keeps the saved one")
}

func TestCallbacksUpdate_NothingToUpdate(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()
	_, _, err := runWithStdin(t, fake, "", "callbacks", "update", "cb-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nothing to update")
	assert.Empty(t, fake.recorded(http.MethodPut, "/cb-1"))
}

func TestCallbacksResolve(t *testing.T) {
	setAgentMode(t, false)

	t.Run("by ID", func(t *testing.T) {
		out, _, err := runWithStdin(t, seededCallbacks(), "", "callbacks", "get", "cb-2", "-o", "json")
		require.NoError(t, err)
		assert.Contains(t, out, `"name": "Audit"`)
	})
	t.Run("not found", func(t *testing.T) {
		_, _, err := runWithStdin(t, seededCallbacks(), "", "callbacks", "get", "nope")
		var detailed gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, gcxerrors.SummaryResourceNotFound, detailed.Summary)
	})
	t.Run("ambiguous name", func(t *testing.T) {
		fake := seededCallbacks()
		fake.callbacks = append(fake.callbacks, investigations.InvestigationCallback{ID: "cb-3", Name: "Audit"})
		_, _, err := runWithStdin(t, fake, "", "callbacks", "delete", "Audit", "--force")
		var detailed gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, "Ambiguous callback name", detailed.Summary)
		assert.Contains(t, detailed.Details, "cb-2, cb-3")
		assert.Empty(t, fake.recorded(http.MethodDelete, "/cb-2"))
	})
}

func TestCallbacksEnableDisable(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()

	out, _, err := runWithStdin(t, fake, "", "callbacks", "enable", "Pager bridge", "-o", "json")
	require.NoError(t, err)
	reqs := fake.recorded(http.MethodPut, "/cb-1/enabled")
	require.Len(t, reqs, 1)
	assert.Equal(t, map[string]any{"enabled": true}, reqs[0].Body)
	var result map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "enabled", result["action"])
	assert.Equal(t, true, result["changed"])
	assert.Empty(t, fake.recorded(http.MethodPut, "/cb-1"), "toggling never uses the full update route")

	_, _, err = runWithStdin(t, fake, "", "callbacks", "disable", "cb-1")
	require.NoError(t, err)
	reqs = fake.recorded(http.MethodPut, "/cb-1/enabled")
	require.Len(t, reqs, 2)
	assert.Equal(t, map[string]any{"enabled": false}, reqs[1].Body)
}

func TestCallbacksDelete(t *testing.T) {
	t.Run("force", func(t *testing.T) {
		setAgentMode(t, false)
		fake := seededCallbacks()
		out, _, err := runWithStdin(t, fake, "", "callbacks", "delete", "Audit", "--force", "-o", "json")
		require.NoError(t, err)
		assert.Len(t, fake.recorded(http.MethodDelete, "/cb-2"), 1)
		assert.Contains(t, out, `"action": "deleted"`)
	})
	t.Run("declined prompt deletes nothing", func(t *testing.T) {
		setAgentMode(t, false)
		t.Setenv("GCX_AUTO_APPROVE", "")
		fake := seededCallbacks()
		_, stderr, err := runWithStdin(t, fake, "n\n", "callbacks", "delete", "Audit")
		require.Error(t, err)
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		require.NotNil(t, detailed.ExitCode)
		assert.Equal(t, gcxerrors.ExitCancelled, *detailed.ExitCode)
		assert.Contains(t, stderr, `Delete investigation callback "Audit" (cb-2)?`)
		assert.Empty(t, fake.recorded(http.MethodDelete, "/cb-2"))
	})
	t.Run("agent mode requires force", func(t *testing.T) {
		setAgentMode(t, true)
		t.Setenv("GCX_AUTO_APPROVE", "")
		fake := seededCallbacks()
		_, _, err := runWithStdin(t, fake, "", "callbacks", "delete", "Audit")
		require.Error(t, err)
		assert.Empty(t, fake.recorded(http.MethodDelete, "/cb-2"))
	})
}

func TestCallbacksTest(t *testing.T) {
	setAgentMode(t, false)

	t.Run("saved callback with an override", func(t *testing.T) {
		fake := seededCallbacks()
		fake.test = investigations.CallbackTestResult{Success: true, StatusCode: 200}
		_, _, err := runWithStdin(t, fake, testToken, "callbacks", "test", "Pager bridge", "--bearer-token-file", "-")
		require.NoError(t, err)
		body := fake.recorded(http.MethodPost, "/test")[0].Body
		assert.Equal(t, map[string]any{"callbackId": "cb-1", "authorization": testToken}, body)
	})
	t.Run("failed delivery exits nonzero after printing the result", func(t *testing.T) {
		fake := seededCallbacks()
		fake.test = investigations.CallbackTestResult{Success: false, StatusCode: 401, Error: "hooks.example.com returned HTTP 401."}
		out, _, err := runWithStdin(t, fake, "", "callbacks", "test", "--url", "https://hooks.example.com/a", "-o", "json")
		emitted, ok := errors.AsType[*gcxerrors.EmittedError](err)
		require.True(t, ok, "want EmittedError, got %v", err)
		assert.Equal(t, gcxerrors.ExitGeneralError, emitted.Code)
		assert.Contains(t, out, `"success": false`)
		body := fake.recorded(http.MethodPost, "/test")[0].Body
		assert.Equal(t, map[string]any{"url": "https://hooks.example.com/a"}, body)
	})
	t.Run("needs a callback or a URL", func(t *testing.T) {
		_, _, err := runWithStdin(t, seededCallbacks(), "", "callbacks", "test")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass a saved CALLBACK")
	})
}

func TestCallbacksPreview(t *testing.T) {
	setAgentMode(t, false)

	fake := seededCallbacks()
	out, _, err := runWithStdin(t, fake, "", "callbacks", "preview", "Pager bridge")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"sources":      []any{"alert", "incident"},
		"sourceLabels": map[string]any{"team": []any{"payments", "checkout"}},
	}, fake.recorded(http.MethodPost, "/preview")[0].Body, "a saved callback's preview applies its source label rules")
	assert.Contains(t, out, "At least 3 investigations from the last 30 days match.")
	assert.Contains(t, out, "CPU alert")

	_, _, err = runWithStdin(t, seededCallbacks(), "", "callbacks", "preview", "Pager bridge", "--source", "api")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not both")
}

// --- per-request callback on investigations create ---

// createHandler serves v2 create. The callbacks list, which create checks
// before it sends a callback, answers listStatus.
func createHandler(t *testing.T, got *map[string]any, listStatus ...int) http.Handler {
	t.Helper()
	status := http.StatusOK
	if len(listStatus) > 0 {
		status = listStatus[0]
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/settings/investigations/callbacks") {
			if status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			writeJSON(w, map[string]any{"data": map[string]any{"callbacks": []any{}, "limit": 10}})
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(got); err != nil {
			t.Errorf("decode create body: %v", err)
		}
		writeJSON(w, map[string]any{"data": investigations.CreateLodestoneResponse{InvestigationID: "inv-1", ChatID: "chat-1"}})
	})
}

func TestCreate_RequestCallback(t *testing.T) {
	setAgentMode(t, false)
	t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")
	t.Setenv("TEST_CALLBACK_SECRET", testSecret)

	var got map[string]any
	out, stderr, err := runWithStdin(t, createHandler(t, &got), testToken,
		"create", "--instruction", "Debug latency",
		"--callback-url", "https://hooks.example.com/one", "--callback-signing-secret-env", "TEST_CALLBACK_SECRET",
		"--callback-bearer-token-file", "-", "--callback-notify", "everyFinish", "--callback-include-summary=false")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"url": "https://hooks.example.com/one", "signingSecret": testSecret, "authorization": testToken,
		"notify": "everyFinish", "includeSummary": false,
	}, got["callback"])
	for _, stream := range []string{out, stderr} {
		assert.NotContains(t, stream, testSecret)
		assert.NotContains(t, stream, testToken)
	}
}

func TestCreate_RequestCallbackNeedsCallbackSupport(t *testing.T) {
	setAgentMode(t, false)
	t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")

	t.Run("an Assistant without callbacks starts nothing", func(t *testing.T) {
		// Assistant versions before callbacks drop the field and start the
		// investigation anyway, so gcx must check first.
		var got map[string]any
		_, _, err := runWithStdin(t, createHandler(t, &got, http.StatusNotFound), "",
			"create", "--instruction", "x", "--callback-url", "https://hooks.example.com/one")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "completion callbacks are not available")
		assert.Nil(t, got, "no investigation is started")
	})
	t.Run("a refused check starts nothing", func(t *testing.T) {
		// A 403 may come from a gateway in front of an Assistant that
		// predates callbacks, so it cannot prove support.
		var got map[string]any
		_, _, err := runWithStdin(t, createHandler(t, &got, http.StatusForbidden), "",
			"create", "--instruction", "x", "--callback-url", "https://hooks.example.com/one")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Could not confirm")
		assert.Nil(t, got, "no investigation is started")
	})
}

func TestCreate_NoCallbackByDefault(t *testing.T) {
	setAgentMode(t, false)
	t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")

	var got map[string]any
	_, _, err := runWithStdin(t, createHandler(t, &got), "", "create", "--instruction", "Debug latency")
	require.NoError(t, err)
	assert.NotContains(t, got, "callback")
}

func TestCreate_RequestCallbackValidation(t *testing.T) {
	setAgentMode(t, false)

	t.Run("callback flag without a URL", func(t *testing.T) {
		t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")
		var got map[string]any
		_, _, err := runWithStdin(t, createHandler(t, &got), "", "create", "--instruction", "x", "--callback-notify", "everyFinish")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "needs a callback URL")
		assert.Nil(t, got)
	})
	t.Run("v1 stacks reject callbacks", func(t *testing.T) {
		t.Setenv("GCX_ASSISTANT_API_VERSION", "v1")
		var got map[string]any
		_, _, err := runWithStdin(t, createHandler(t, &got), "", "create", "--title", "x", "--callback-url", "https://hooks.example.com/one")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "--callback-")
		assert.Contains(t, err.Error(), "only supported on stacks with the v2 investigations API")
		assert.Nil(t, got)
	})
}

func TestCreate_CallbackFlagsAreExperimental(t *testing.T) {
	root := investigations.Commands(newGetLoader(t, seededCallbacks()))
	create, _, err := root.Find([]string{"create"})
	require.NoError(t, err)
	var seen int
	create.Flags().VisitAll(func(f *pflag.Flag) {
		if strings.HasPrefix(f.Name, "callback-") {
			seen++
			assert.True(t, strings.HasPrefix(f.Usage, "[experimental] "), "--%s is public preview on a stable command", f.Name)
		}
	})
	assert.Equal(t, 9, seen)
}

func TestCallbacks_PayloadLogLeavesOutCredentials(t *testing.T) {
	setAgentMode(t, false)
	t.Setenv("GCX_ASSISTANT_API_VERSION", "v2")
	t.Setenv("TEST_CALLBACK_SECRET", testSecret)
	const hookURL = "https://hooks.example.com/private-path"
	tests := []struct {
		name    string
		handler func(t *testing.T) http.Handler
		args    []string
	}{
		{"create", func(*testing.T) http.Handler { return seededCallbacks() }, []string{
			"callbacks", "create", "--name", "CI", "--source", "api", "--url", hookURL,
			"--signing-secret-env", "TEST_CALLBACK_SECRET", "--bearer-token-file", "-",
		}},
		{"update", func(*testing.T) http.Handler { return seededCallbacks() }, []string{
			"callbacks", "update", "Pager bridge", "--url", hookURL,
			"--signing-secret-env", "TEST_CALLBACK_SECRET", "--bearer-token-file", "-",
		}},
		{"test", func(*testing.T) http.Handler {
			fake := seededCallbacks()
			fake.test = investigations.CallbackTestResult{Success: true, StatusCode: 200}
			return fake
		}, []string{
			"callbacks", "test", "--url", hookURL,
			"--signing-secret-env", "TEST_CALLBACK_SECRET", "--bearer-token-file", "-",
		}},
		{"investigation with a callback", func(t *testing.T) http.Handler {
			t.Helper()
			var got map[string]any
			return createHandler(t, &got)
		}, []string{
			"create", "--instruction", "x", "--callback-url", hookURL,
			"--callback-signing-secret-env", "TEST_CALLBACK_SECRET", "--callback-bearer-token-file", "-",
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			log, err := runWithPayloadLog(t, tc.handler(t), testToken, tc.args...)
			require.NoError(t, err)
			require.Contains(t, log, "http response dump", "payload logging must be on for this test to mean anything")
			assert.Contains(t, log, "[body omitted: it carries secrets]")
			for _, secret := range []string{testSecret, testToken, "private-path"} {
				assert.NotContains(t, log, secret)
			}
		})
	}
}

// --- source label rules ---

func TestCallbacksCreate_SourceLabels(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()

	out, _, err := runWithStdin(t, fake, "",
		"callbacks", "create", "--name", "Payments", "--source", "alert", "--url", "https://hooks.example.com/a",
		"--source-label", "team=payments", "--source-label", "team=checkout", "--source-label", "team=payments",
		"--source-label", "env=prod=eu", "-o", "json")
	require.NoError(t, err)

	body := fake.recorded(http.MethodPost, "")[0].Body
	assert.Equal(t, map[string]any{
		"team": []any{"payments", "checkout"},
		"env":  []any{"prod=eu"},
	}, body["sourceLabels"], "a repeated name adds a value once; only the first = splits")
	assert.Contains(t, out, `"sourceLabels"`)
	assert.Empty(t, fake.recorded(http.MethodPut, "/new-id/enabled"))
}

func TestCallbacksCreate_NoSourceLabelsSendsNone(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()
	_, _, err := runWithStdin(t, fake, "", "callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a")
	require.NoError(t, err)
	assert.NotContains(t, fake.recorded(http.MethodPost, "")[0].Body, "sourceLabels")
}

func TestCallbacks_RejectsBadSourceLabels(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no equals", []string{"callbacks", "create", "--name", "x", "--source", "api", "--url", "https://h.example.com", "--source-label", "team"}, "use NAME=VALUE"},
		{"empty name", []string{"callbacks", "create", "--name", "x", "--source", "api", "--url", "https://h.example.com", "--source-label", "=payments"}, "use NAME=VALUE"},
		{"empty value", []string{"callbacks", "preview", "--source", "api", "--source-label", "team="}, "use NAME=VALUE"},
		{"set and clear", []string{"callbacks", "update", "Audit", "--source-label", "team=a", "--clear-source-labels"}, "not both"},
		{"saved callback and rules", []string{"callbacks", "preview", "Audit", "--source-label", "team=a"}, "not both"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := seededCallbacks()
			_, _, err := runWithStdin(t, fake, "", tc.args...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			fake.mu.Lock()
			defer fake.mu.Unlock()
			assert.Empty(t, fake.requests, "bad input is refused before anything is sent")
		})
	}
}

func TestCallbacksUpdate_SourceLabels(t *testing.T) {
	setAgentMode(t, false)

	t.Run("replaces the saved rules", func(t *testing.T) {
		fake := seededCallbacks()
		_, _, err := runWithStdin(t, fake, "", "callbacks", "update", "Pager bridge", "--source-label", "team=search")
		require.NoError(t, err)
		body := fake.recorded(http.MethodPut, "/cb-1")[0].Body
		assert.Equal(t, map[string]any{"team": []any{"search"}}, body["sourceLabels"])
	})
	t.Run("clear sends an empty object", func(t *testing.T) {
		fake := seededCallbacks()
		_, _, err := runWithStdin(t, fake, "", "callbacks", "update", "Pager bridge", "--clear-source-labels")
		require.NoError(t, err)
		body := fake.recorded(http.MethodPut, "/cb-1")[0].Body
		require.Contains(t, body, "sourceLabels")
		assert.Equal(t, map[string]any{}, body["sourceLabels"])
	})
	t.Run("other changes keep the saved rules", func(t *testing.T) {
		fake := seededCallbacks()
		_, _, err := runWithStdin(t, fake, "", "callbacks", "update", "Pager bridge", "--name", "Renamed")
		require.NoError(t, err)
		assert.NotContains(t, fake.recorded(http.MethodPut, "/cb-1")[0].Body, "sourceLabels",
			"an omitted sourceLabels keeps the saved rules")
	})
}

func TestCallbacksPreview_SourceLabels(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()
	_, _, err := runWithStdin(t, fake, "", "callbacks", "preview", "--source", "alert", "--source-label", "team=payments")
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"sources":      []any{"alert"},
		"sourceLabels": map[string]any{"team": []any{"payments"}},
	}, fake.recorded(http.MethodPost, "/preview")[0].Body)
}

func TestCallbacksList_ShowsSourceLabels(t *testing.T) {
	setAgentMode(t, false)
	out, _, err := runWithStdin(t, seededCallbacks(), "", "callbacks", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "SOURCE LABELS")
	assert.Contains(t, out, "team=payments|checkout")

	out, _, err = runWithStdin(t, seededCallbacks(), "", "callbacks", "get", "Pager bridge", "-o", "yaml")
	require.NoError(t, err)
	assert.Contains(t, out, "sourceLabels:\n  team:\n  - payments\n  - checkout")
}

// An Assistant from before source label rules ignores them, so a callback
// saved there would get every investigation from its sources.
func TestCallbacks_SourceLabelsOnOlderAssistant(t *testing.T) {
	setAgentMode(t, false)

	t.Run("update refuses before saving", func(t *testing.T) {
		fake := seededCallbacks()
		fake.noSourceLabels = true
		_, _, err := runWithStdin(t, fake, "", "callbacks", "update", "Audit", "--source-label", "team=a")
		var detailed gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, "Source label rules are not available on this stack", detailed.Summary)
		assert.Empty(t, fake.recorded(http.MethodPut, "/cb-2"))
	})
	t.Run("create turns off the callback it saved without rules", func(t *testing.T) {
		fake := seededCallbacks()
		fake.noSourceLabels = true
		_, _, err := runWithStdin(t, fake, "", "callbacks", "create", "--name", "Payments", "--source", "alert",
			"--url", "https://hooks.example.com/a", "--source-label", "team=payments")
		var detailed gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, "Investigation callback saved without its source label rules", detailed.Summary)
		assert.Contains(t, detailed.Details, "turned it off")
		assert.Contains(t, detailed.Suggestions[0], "callbacks delete new-id")
		toggles := fake.recorded(http.MethodPut, "/new-id/enabled")
		require.Len(t, toggles, 1)
		assert.Equal(t, false, toggles[0].Body["enabled"])
	})
	t.Run("create without rules works as before", func(t *testing.T) {
		fake := seededCallbacks()
		fake.noSourceLabels = true
		_, _, err := runWithStdin(t, fake, "", "callbacks", "create", "--name", "CI", "--source", "api", "--url", "https://hooks.example.com/a")
		require.NoError(t, err)
		assert.Empty(t, fake.recorded(http.MethodPut, "/new-id/enabled"))
	})
}

func TestCallbacksCreate_AcceptsTeamGrotSource(t *testing.T) {
	setAgentMode(t, false)
	fake := seededCallbacks()
	_, _, err := runWithStdin(t, fake, "", "callbacks", "create", "--name", "Grots", "--source", "Agent,api",
		"--url", "https://hooks.example.com/a")
	require.NoError(t, err)
	assert.Equal(t, []any{"agent", "api"}, fake.recorded(http.MethodPost, "")[0].Body["sources"])
}
