package alert_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

const (
	syncConfigPath = "/apis/" + rtGroup + "/v1beta1/namespaces/default/configs/default"
	syncField      = "externalAlertmanagerSync"
	syncCondition  = "ExternalAlertmanagerSynced"
)

type syncReply struct {
	version, specUID string
	status           map[string]any
}

func (r syncReply) object() map[string]any {
	return map[string]any{
		"apiVersion": rtGroup + "/v1beta1",
		"kind":       "Config",
		"metadata":   map[string]any{"name": "default", "namespace": "default", "resourceVersion": r.version},
		"spec":       map[string]any{syncField: syncSource(r.specUID), "other": map[string]any{"kept": true}},
		"status":     r.status,
	}
}

func syncSource(uid string) map[string]any {
	if uid == "" {
		return map[string]any{}
	}
	return map[string]any{"datasourceUid": uid}
}

func syncObserved(uid, origin, state, reason, message string) map[string]any {
	return map[string]any{
		syncField: map[string]any{"datasourceUid": uid, "origin": origin, "identifier": "a-slot"},
		"conditions": []any{
			map[string]any{"type": "Unrelated", "status": "True", "reason": "Ignored"},
			map[string]any{"type": syncCondition, "status": state, "reason": reason, "message": message, "lastTransitionTime": "2026-01-01T00:00:00Z"},
		},
	}
}

type syncRequest struct {
	method string
	reply  func(http.ResponseWriter, *http.Request)
}

func syncGet(obj map[string]any) syncRequest {
	return syncRequest{method: http.MethodGet, reply: func(w http.ResponseWriter, _ *http.Request) {
		writeNativeJSON(w, http.StatusOK, obj)
	}}
}

func syncGetError(code int, message string) syncRequest {
	return syncRequest{method: http.MethodGet, reply: func(w http.ResponseWriter, _ *http.Request) {
		writeNativeStatus(w, code, message)
	}}
}

type syncUpdate struct {
	version, uid string
	dryRun       bool
	code         int
	message      string
	status       map[string]any
}

func (s syncUpdate) expect(t *testing.T) syncRequest {
	t.Helper()
	return syncRequest{method: http.MethodPut, reply: func(w http.ResponseWriter, r *http.Request) {
		obj := decodeBody(r)
		assert.Equal(t, rtGroup+"/v1beta1", obj["apiVersion"])
		assert.Equal(t, "Config", obj["kind"])
		assert.NotContains(t, obj, "status")
		assert.Equal(t, map[string]any{"name": "default", "namespace": "default", "resourceVersion": s.version}, obj["metadata"])
		assert.Equal(t, map[string]any{syncField: syncSource(s.uid), "other": map[string]any{"kept": true}}, obj["spec"])
		if s.dryRun {
			assert.Equal(t, []string{"All"}, r.URL.Query()["dryRun"])
		} else {
			assert.NotContains(t, r.URL.Query(), "dryRun")
		}
		if s.code != 0 {
			writeNativeStatus(w, s.code, s.message)
			return
		}
		writeNativeJSON(w, http.StatusOK, syncReply{version: "saved", specUID: s.uid, status: s.status}.object())
	}}
}

func syncBinding(t *testing.T, resource string, steps ...syncRequest) native.Binding {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(requests.Add(1)) - 1
		if !assert.Less(t, i, len(steps), "unexpected request: %s %s", r.Method, r.URL) ||
			!assert.Equal(t, steps[i].method, r.Method) || !assert.Equal(t, syncConfigPath, r.URL.Path) {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		steps[i].reply(w, r)
	}))
	t.Cleanup(func() { assert.EqualValues(t, len(steps), requests.Load(), "number of requests") })

	group := &metav1.APIGroup{Name: rtGroup, Versions: []metav1.GroupVersionForDiscovery{
		{GroupVersion: rtGroup + "/v0alpha1", Version: "v0alpha1"},
		{GroupVersion: rtGroup + "/v1beta1", Version: "v1beta1"},
	}}
	group.PreferredVersion = group.Versions[1]
	disco := &staticDiscovery{groups: []*metav1.APIGroup{group}}
	if resource == "" {
		disco.groups = nil
	} else {
		for _, v := range group.Versions {
			disco.resources = append(disco.resources, &metav1.APIResourceList{
				GroupVersion: v.GroupVersion, APIResources: []metav1.APIResource{{Name: resource, SingularName: "config", Kind: "Config", Namespaced: true}},
			})
		}
	}
	client := srv.Client()
	loader := staticLoader{cfg: config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL, Transport: client.Transport}, Namespace: "default"}}
	return native.Bind(loader, native.Config{Group: rtGroup, Resource: "configs"},
		native.WithRegistry(func(ctx context.Context, _ config.NamespacedRESTConfig) (*discovery.Registry, error) {
			return discovery.NewCachedRegistry(ctx, disco)
		}))
}

func runSync(t *testing.T, binding native.Binding, answer string, args ...string) (string, string, error) {
	t.Helper()
	cmd := alert.NewAlertmanagerSyncCommandForTest(binding)
	cmd.SetContext(t.Context())
	return runCmdSplit(t, cmd, append([]string{"alertmanager-sync"}, args...), answer)
}

func TestAlertmanagerSyncValidationBeforeLoad(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		message string
	}{
		{args: []string{"update"}, message: "--datasource UID is required"},
		{args: []string{"update", "--datasource="}, message: "--datasource UID must not be empty"},
		{args: []string{"update", "--datasource", " \t\u00a0 "}, message: "--datasource UID must not be empty"},
		{args: []string{"update", "--datasource", "uid", "-o", ""}, message: "invalid output options"},
		{args: []string{"delete", "-o", "text", "--json", "action"}, message: "invalid output options"},
		{args: []string{"get", "another"}, message: "unknown command"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			binding := native.Func(func(context.Context, native.LoadOptions) (native.Access, error) {
				t.Fatal("invalid flags reached config loading")
				return native.Access{}, nil
			})
			out, stderr, err := runSync(t, binding, "", tc.args...)
			require.ErrorContains(t, err, tc.message)
			assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
			assert.Empty(t, out)
			assert.Empty(t, stderr)
		})
	}
}

func TestAlertmanagerSyncGet(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	obj := syncReply{version: "7", specUID: "new-uid", status: syncObserved("old-uid", "api", "True", "SyncSucceeded", "Latest sync message")}.object()
	for _, format := range []string{"table", "json", "yaml"} {
		t.Run(format, func(t *testing.T) {
			args := []string{"get"}
			if format != "table" {
				args = append(args, "-o", format)
			}
			out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj)), "", args...)
			require.NoError(t, err)
			assert.Empty(t, stderr)
			if format == "table" {
				for _, value := range []string{"DATASOURCE", "SYNCED DATASOURCE", "ORIGIN", "IDENTIFIER", "STATUS", "REASON", "LAST TRANSITION", "MESSAGE", "new-uid", "old-uid", "api", "a-slot", "True", "SyncSucceeded", "2026-01-01T00:00:00Z", "Latest sync message"} {
					assert.Contains(t, out, value)
				}
				assert.NotContains(t, out, "Ignored")
				return
			}
			var got map[string]any
			if format == "json" {
				require.NoError(t, json.Unmarshal([]byte(out), &got))
			} else {
				require.NoError(t, yaml.Unmarshal([]byte(out), &got))
			}
			assert.Equal(t, obj, got)
		})
	}
}

func TestAlertmanagerSyncUpdateWithoutPrompt(t *testing.T) {
	for _, tc := range []struct {
		name, current, input, uid string
		dryRun, agent             bool
	}{
		{name: "first enable with padded unicode", input: " \t\u544a\u8b66\u00a0", uid: "\u544a\u8b66"},
		{name: "same source still writes", current: "mimir", input: "mimir", uid: "mimir"},
		{name: "server dry run and no client length limit", input: strings.Repeat("x", 300), uid: strings.Repeat("x", 300), dryRun: true},
		{name: "dry run of source change in human mode", current: "old", input: "mimir", uid: "mimir", dryRun: true},
		{name: "dry run of source change in agent mode", current: "old", input: "mimir", uid: "mimir", dryRun: true, agent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setAgentMode(t, tc.agent)
			obj := syncReply{version: "7", specUID: tc.current, status: syncObserved("previous", "api", "True", "SyncSucceeded", "")}.object()
			put := syncUpdate{version: "7", uid: tc.uid, dryRun: tc.dryRun}
			args := []string{"update", "--datasource", tc.input, "-o", "json"}
			if tc.dryRun {
				args = append(args, "--dry-run")
			}
			out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj), put.expect(t)), "", args...)
			require.NoError(t, err)
			assert.Empty(t, stderr)
			assert.Contains(t, out, `"action": "updated"`)
			assert.Equal(t, tc.dryRun, strings.Contains(out, `"dry_run": true`))
		})
	}
}

func TestAlertmanagerSyncMutationProjections(t *testing.T) {
	setAgentMode(t, true)
	for _, tc := range []struct {
		name, flag, value string
		want              any
	}{
		{name: "agent default", want: map[string]any{
			"type": "gcx.mutation", "schema_version": "1", "action": "updated", "dry_run": true,
			"target": map[string]any{"kind": "Config", "name": "default", "namespace": "default"},
		}},
		{name: "field selection", flag: "--json", value: "action,dry_run", want: map[string]any{"action": "updated", "dry_run": true}},
		{name: "jq expression", flag: "--jq", value: ".target.name", want: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := []string{"update", "--datasource=mimir", "--dry-run"}
			if tc.flag != "" {
				args = append(args, tc.flag, tc.value)
			}
			put := syncUpdate{version: "7", uid: "mimir", dryRun: true}
			binding := syncBinding(t, "configs", syncGet(syncReply{version: "7"}.object()), put.expect(t))
			out, stderr, err := runSync(t, binding, "", args...)
			require.NoError(t, err)
			assert.Equal(t, tc.want, decodeSingleJSONDocument(t, out))
			assert.Empty(t, stderr)
		})
	}
}

func TestAlertmanagerSyncExistingSourceConfirmation(t *testing.T) {
	for _, operation := range []string{"update", "delete"} {
		t.Run(operation, func(t *testing.T) {
			for _, tc := range []struct {
				name, answer       string
				agent, force, auto bool
				code               int
			}{
				{name: "confirm", answer: "y\n"},
				{name: "decline", answer: "n\n", code: gcxerrors.ExitCancelled},
				{name: "force", force: true},
				{name: "auto approve", auto: true},
				{name: "agent requires force", agent: true, code: gcxerrors.ExitGeneralError},
				{name: "agent accepts force", agent: true, force: true},
				{name: "agent accepts auto approve without force", agent: true, auto: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					setAgentMode(t, tc.agent)
					t.Setenv("GCX_AUTO_APPROVE", strconv.FormatBool(tc.auto))
					uid, action := "", "cleared"
					prompt := `Stop auto-sync from "old-uid"? The staged configuration stays in Grafana.`
					args := []string{operation, "-o", "json"}
					if operation == "update" {
						uid, action = "new-uid", "updated"
						args = append(args, "--datasource", uid)
						prompt = `Replace auto-sync source "old-uid" with "new-uid"? The staged configuration that sync keeps is replaced.`
					}
					if tc.force {
						args = append(args, "--force")
					}
					steps := []syncRequest{syncGet(syncReply{version: "7", specUID: "old-uid"}.object())}
					if tc.code == gcxerrors.ExitSuccess {
						steps = append(steps, syncUpdate{version: "7", uid: uid}.expect(t))
					}
					out, stderr, err := runSync(t, syncBinding(t, "configs", steps...), tc.answer, args...)
					assert.Equal(t, tc.code, exitCodeOf(err), "error: %v", err)
					if tc.code == gcxerrors.ExitSuccess {
						assert.Contains(t, out, `"action": "`+action+`"`)
					} else {
						assert.Empty(t, out)
					}
					if tc.agent && !tc.force && !tc.auto {
						require.ErrorIs(t, err, providers.ErrAgentModeRequiresForce)
					}
					if tc.answer != "" {
						assert.Contains(t, stderr, prompt)
					} else {
						assert.Empty(t, stderr)
					}
				})
			}
		})
	}
}

func TestAlertmanagerSyncDeleteWithoutConfiguredSource(t *testing.T) {
	setAgentMode(t, false)
	for _, tc := range []struct {
		name string
		spec map[string]any
	}{
		{name: "no sync setting", spec: map[string]any{}},
		{name: "no UID", spec: map[string]any{syncField: map[string]any{}}},
		{name: "empty UID", spec: map[string]any{syncField: map[string]any{"datasourceUid": ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := syncReply{}.object()
			obj["spec"] = tc.spec
			out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj)), "", "delete")
			require.NoError(t, err)
			assert.Contains(t, out, "auto-sync is not configured\n")
			assert.Empty(t, stderr)

			t.Run("operator manages sync", func(t *testing.T) {
				obj := syncReply{status: syncObserved("ini-uid", "ini", "True", "SyncSucceeded", "")}.object()
				obj["spec"] = tc.spec
				out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj)), "", "delete")
				require.NoError(t, err)
				assert.Contains(t, out, "auto-sync is not configured\n")
				assert.Contains(t, stderr, "The operator setting unified_alerting.external_alertmanager_uid still controls sync.")
				assert.NotContains(t, stderr, "[y/N]")
			})
		})
	}
}

func TestAlertmanagerSyncDeleteWarnsAboutOperatorOverride(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	obj := syncReply{version: "7", specUID: "api-uid"}.object()
	put := syncUpdate{version: "7", status: syncObserved("ini-uid", "ini", "True", "SyncSucceeded", "")}
	out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj), put.expect(t)), "", "delete", "--force")
	require.NoError(t, err)
	assert.Contains(t, out, "The staged configuration stays in Grafana.")
	assert.Contains(t, stderr, "unified_alerting.external_alertmanager_uid still controls sync")
}

func TestAlertmanagerSyncRejectsMissingResourceVersion(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	obj := syncReply{specUID: "old"}.object()
	out, stderr, err := runSync(t, syncBinding(t, "configs", syncGet(obj)), "y\n", "update", "--datasource", "new")
	require.ErrorContains(t, err, "has no resource version")
	assert.Empty(t, out)
	assert.Empty(t, stderr)
}

func TestAlertmanagerSyncRetriesOnlyUnchangedSpec(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	t.Setenv("GCX_AUTO_APPROVE", "false")
	for _, tc := range []struct {
		name, nextUID, wantError string
		exhausted                bool
	}{
		{name: "worker changed status and resourceVersion", nextUID: "old"},
		{name: "another user changed the source", nextUID: "concurrent", wantError: "auto-sync configuration changed concurrently; run 'gcx alert alertmanager-sync get' and try again"},
		{name: "only three write attempts", nextUID: "old", wantError: "still conflicts after 3 attempts", exhausted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := []syncRequest{
				syncGet(syncReply{version: "7", specUID: "old"}.object()),
				syncUpdate{version: "7", uid: "new", code: http.StatusConflict, message: "the object has been modified"}.expect(t),
				syncGet(syncReply{version: "8", specUID: tc.nextUID, status: syncObserved("old", "api", "False", "MimirFetchFailed", "")}.object()),
			}
			if tc.exhausted {
				steps = append(steps,
					syncUpdate{version: "8", uid: "new", code: http.StatusConflict}.expect(t),
					syncGet(syncReply{version: "9", specUID: "old"}.object()),
					syncUpdate{version: "9", uid: "new", code: http.StatusConflict}.expect(t),
					syncGet(syncReply{version: "10", specUID: "old"}.object()),
				)
			} else if tc.wantError == "" {
				steps = append(steps, syncUpdate{version: "8", uid: "new"}.expect(t))
			}
			out, stderr, err := runSync(t, syncBinding(t, "configs", steps...), "y\n", "update", "--datasource", "new")
			assert.Equal(t, 1, strings.Count(stderr, "Replace auto-sync source"))
			if tc.wantError == "" {
				require.NoError(t, err)
				assert.Contains(t, out, "Updated the auto-sync setting")
				return
			}
			require.ErrorContains(t, err, tc.wantError)
			assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
			assert.Empty(t, out)
		})
	}
}

func TestAlertmanagerSyncStopsWhenConflictRetryGetFails(t *testing.T) {
	setAgentMode(t, false)
	const readFailure = "config unavailable during retry"
	const conflict = "the object has been modified"
	put := syncUpdate{version: "7", uid: "mimir", code: http.StatusConflict, message: conflict}
	binding := syncBinding(t, "configs",
		syncGet(syncReply{version: "7"}.object()), put.expect(t),
		syncGetError(http.StatusInternalServerError, readFailure),
	)
	out, stderr, err := runSync(t, binding, "", "update", "--datasource=mimir")
	require.ErrorContains(t, err, readFailure)
	require.ErrorContains(t, err, conflict)
	assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
	assert.Empty(t, out)
	assert.Empty(t, stderr)
}

func TestAlertmanagerSyncNotFound(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	for _, args := range [][]string{{"get"}, {"update", "--datasource=uid"}, {"delete"}} {
		t.Run(args[0], func(t *testing.T) {
			for _, tc := range []struct {
				name, resource string
				steps          []syncRequest
			}{
				{name: "singleton missing", resource: "configs", steps: []syncRequest{syncGetError(http.StatusNotFound, "config not found")}},
				{name: "group missing"},
				{name: "resource missing", resource: "routingtrees"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					out, stderr, err := runSync(t, syncBinding(t, tc.resource, tc.steps...), "", args...)
					require.ErrorContains(t, err, "auto-sync configuration not found: the instance may have alerting.syncExternalAlertmanager disabled, or Grafana has not created it yet")
					assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
					assert.Empty(t, out)
					assert.Empty(t, stderr)
				})
			}
		})
	}
}

func TestAlertmanagerSyncUpdateNotFoundShowsToggleHint(t *testing.T) {
	setAgentMode(t, false)
	put := syncUpdate{version: "7", uid: "mimir", code: http.StatusNotFound, message: "config not found"}
	binding := syncBinding(t, "configs", syncGet(syncReply{version: "7"}.object()), put.expect(t))
	out, stderr, err := runSync(t, binding, "", "update", "--datasource=mimir")
	require.ErrorContains(t, err, "auto-sync configuration not found: the instance may have alerting.syncExternalAlertmanager disabled, or Grafana has not created it yet")
	assert.True(t, apierrors.IsNotFound(err), "the error should retain the HTTP 404 cause")
	assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
	assert.Empty(t, out)
	assert.Empty(t, stderr)
}

func TestAlertmanagerSyncUpdatePreservesServerErrors(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "false")
	for _, tc := range []struct {
		status, exit int
		message      string
	}{
		{http.StatusBadRequest, gcxerrors.ExitGeneralError, "externalAlertmanagerSync.datasourceUid: external alertmanager UID sync is disabled on this instance"},
		{http.StatusUnprocessableEntity, gcxerrors.ExitGeneralError, "externalAlertmanagerSync.datasourceUid: datasource must be of type alertmanager"},
		{http.StatusForbidden, gcxerrors.ExitAuthFailure, "user cannot update configs"},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			put := syncUpdate{version: "7", uid: "mimir", code: tc.status, message: tc.message}
			binding := syncBinding(t, "configs", syncGet(syncReply{version: "7"}.object()), put.expect(t))
			out, stderr, err := runSync(t, binding, "", "update", "--datasource=mimir")
			require.Error(t, err)
			assert.Equal(t, tc.exit, exitCodeOf(err))
			assert.Contains(t, fail.ErrorToDetailedError(err).Error(), tc.message)
			assert.Empty(t, out)
			assert.Empty(t, stderr)
		})
	}
}
