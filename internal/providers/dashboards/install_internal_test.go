package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/fatih/color"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/grafanameta"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
)

// catalogDashboard is a grafana.com download: classic JSON with an input for
// its datasource, as "Export for sharing externally" writes it.
const catalogDashboard = `{
  "__inputs": [{"name": "DS_PROMETHEUS", "label": "prometheus", "type": "datasource", "pluginId": "prometheus"}],
  "__requires": [{"type": "datasource", "id": "prometheus"}],
  "id": null,
  "uid": "k6-prom",
  "gnetId": 19665,
  "title": "k6 Prometheus",
  "panels": [{"type": "stat", "datasource": {"type": "prometheus", "uid": "${DS_PROMETHEUS}"}}],
  "templating": {"list": [{"name": "testid", "type": "query", "datasource": {"uid": "${DS_PROMETHEUS}"}}]}
}`

func installTestDesc() resources.Descriptor {
	return resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "dashboard.grafana.app", Version: "v1beta1"},
		Kind:         "Dashboard", Singular: "dashboard", Plural: "dashboards",
	}
}

func catalogSource() installSource { return installSource{Kind: "grafana.com", ID: 19665, Revision: 3} }
func fileSource() installSource    { return installSource{Kind: "file", Path: "dash.json"} }

func newInstallOpts(set func(o *installOpts)) *installOpts {
	o := &installOpts{}
	o.setup(pflag.NewFlagSet("install", pflag.ContinueOnError))
	if set != nil {
		set(o)
	}
	return o
}

func prepare(t *testing.T, data string, source installSource, set func(o *installOpts)) *preparedDashboard {
	t.Helper()
	p, err := prepareInstall([]byte(data), source, newInstallOpts(set))
	require.NoError(t, err)
	return p
}

func prepareErr(t *testing.T, data string, source installSource, set func(o *installOpts)) error {
	t.Helper()
	_, err := prepareInstall([]byte(data), source, newInstallOpts(set))
	require.Error(t, err)
	return err
}

func specText(t *testing.T, p *preparedDashboard) string {
	t.Helper()
	data, err := json.Marshal(p.Spec)
	require.NoError(t, err)
	return string(data)
}

// requireUsageError checks that err is a usage error: exit code 2.
func requireUsageError(t *testing.T, err error) {
	t.Helper()
	requireExitCode(t, err, gcxerrors.ExitUsageError)
}

func TestInstallOptsValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		set  func(o *installOpts)
		err  string
	}{
		{name: "grafana.com ID", set: func(o *installOpts) { o.GrafanaCom = 19665 }},
		{name: "grafana.com ID and revision", set: func(o *installOpts) { o.GrafanaCom, o.Revision = 19665, 2 }},
		{name: "file", set: func(o *installOpts) { o.Filename = "k6-runs.json" }},
		{name: "stdin", set: func(o *installOpts) { o.Filename = "-" }},
		{name: "version-only API version", set: func(o *installOpts) { o.GrafanaCom, o.APIVersion = 19665, "v1" }},
		{name: "no source", set: func(*installOpts) {}, err: "--grafana-com <id> or --filename / -f <file> is required"},
		{
			name: "both sources", set: func(o *installOpts) { o.GrafanaCom, o.Filename = 19665, "k6-runs.json" },
			err: "--grafana-com and --filename / -f can't be combined",
		},
		{name: "negative ID", set: func(o *installOpts) { o.GrafanaCom = -1 }, err: "must be a grafana.com dashboard ID"},
		{
			name: "revision of a file", set: func(o *installOpts) { o.Filename, o.Revision = "k6-runs.json", 2 },
			err: "--revision only applies with --grafana-com",
		},
		{name: "negative revision", set: func(o *installOpts) { o.GrafanaCom, o.Revision = 19665, -2 }, err: "positive revision number"},
		{
			name: "input without value", set: func(o *installOpts) { o.GrafanaCom, o.Inputs = 19665, []string{"DS_PROMETHEUS"} },
			err: "must be NAME=VALUE",
		},
		{
			name: "input with an empty value", set: func(o *installOpts) { o.GrafanaCom, o.Inputs = 19665, []string{"DS_PROMETHEUS="} },
			err: `--input "DS_PROMETHEUS=" has no value after the =`,
		},
		{
			name: "empty --uid", set: func(o *installOpts) { o.GrafanaCom, o.UID, o.uidSet = 19665, " ", true },
			err: "--uid is empty",
		},
		{
			name: "bare group as API version", set: func(o *installOpts) { o.GrafanaCom, o.APIVersion = 19665, "dashboard.grafana.app" },
			err: "is not a version",
		},
		{
			name: "v2 API version", set: func(o *installOpts) { o.GrafanaCom, o.APIVersion = 19665, "dashboard.grafana.app/v2beta1" },
			err: "isn't a version of the classic dashboard model",
		},
		{
			name: "empty API version", set: func(o *installOpts) { o.GrafanaCom, o.APIVersion = 19665, "" },
			err: "isn't a version of the classic dashboard model",
		},
		{
			name: "API version of another group", set: func(o *installOpts) { o.GrafanaCom, o.APIVersion = 19665, "folder.grafana.app/v1" },
			err: "is not in group",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newInstallOpts(tc.set).Validate()
			if tc.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.err)
		})
	}
}

func TestDecodeDashboard(t *testing.T) {
	t.Parallel()

	t.Run("accepts dashboards from before schema version 16, with rows", func(t *testing.T) {
		t.Parallel()
		p := prepare(t, `{"uid": "old", "title": "Old", "schemaVersion": 12, "rows": [{"panels": [{"type": "graph"}]}]}`, fileSource(), nil)
		assert.Equal(t, "old", p.UID)
		assert.Contains(t, p.Spec, "rows")
	})

	t.Run("refuses v2 dashboard JSON", func(t *testing.T) {
		t.Parallel()
		err := prepareErr(t, `{"title": "x", "elements": {}, "layout": {}}`, fileSource(), nil)
		require.ErrorContains(t, err, "is a v2 dashboard")
		requireUsageError(t, err)
	})

	t.Run("refuses JSON that isn't a dashboard", func(t *testing.T) {
		t.Parallel()
		require.ErrorContains(t, prepareErr(t, `{"name": "package"}`, fileSource(), nil), "has neither panels nor rows")
	})

	t.Run("refuses manifests, suggesting what takes them", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, manifest string
			suggest        []string
			not            string
		}{
			{
				name: "classic Dashboard",
				manifest: `{"apiVersion": "dashboard.grafana.app/v1beta1", "kind": "Dashboard",
				  "metadata": {"name": "m"}, "spec": {"uid": "orig", "title": "y", "panels": []}}`,
				suggest: []string{
					"gcx dashboards create -f dash.json --api-version dashboard.grafana.app/v1beta1",
					"Install the dashboard in its spec field instead",
				},
			},
			{
				name:     "YAML Dashboard",
				manifest: "apiVersion: dashboard.grafana.app/v1beta1\nkind: Dashboard\nmetadata:\n  name: m\nspec:\n  title: Y\n  panels: []\n",
				suggest:  []string{"gcx dashboards create -f dash.json --api-version dashboard.grafana.app/v1beta1"},
			},
			{
				name: "v2 Dashboard",
				manifest: `{"apiVersion": "dashboard.grafana.app/v2beta1", "kind": "Dashboard",
				  "metadata": {"name": "v2"}, "spec": {"title": "v2", "elements": {}, "layout": {}}}`,
				suggest: []string{"gcx dashboards create -f dash.json --api-version dashboard.grafana.app/v2beta1"},
				not:     "spec field",
			},
			{
				name:     "Folder",
				manifest: `{"apiVersion": "folder.grafana.app/v1", "kind": "Folder", "metadata": {"name": "f"}}`,
				suggest:  []string{"gcx resources push -p dash.json"},
				not:      "dashboards create",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := prepareErr(t, tc.manifest, fileSource(), nil)
				require.ErrorContains(t, err, "manifest, and install takes a plain dashboard in JSON or YAML")
				requireUsageError(t, err)
				for _, want := range tc.suggest {
					require.ErrorContains(t, err, want)
				}
				if tc.not != "" {
					assert.NotContains(t, err.Error(), tc.not)
				}
			})
		}
	})

	t.Run("reads YAML", func(t *testing.T) {
		t.Parallel()
		p := prepare(t, "uid: from-yaml\ntitle: YAML\nrevision: 4\npanels:\n  - type: stat\n", fileSource(), nil)
		assert.Equal(t, "from-yaml", p.UID)
		assert.Equal(t, 4, p.Revision)
	})

	t.Run("refuses empty and invalid files", func(t *testing.T) {
		t.Parallel()
		require.ErrorContains(t, prepareErr(t, "  \n", fileSource(), nil), "is empty")
		require.ErrorContains(t, prepareErr(t, `{"uid": `, fileSource(), nil), "isn't valid dashboard JSON")
	})
}

func TestPrepareInstall(t *testing.T) {
	t.Parallel()

	t.Run("fills in a catalog dashboard's datasource", func(t *testing.T) {
		t.Parallel()
		p := prepare(t, catalogDashboard, catalogSource(), func(o *installOpts) { o.Datasource = "prom-uid" })
		assert.Equal(t, "k6-prom", p.UID)
		assert.Equal(t, 3, p.Revision, "the grafana.com revision is the dashboard's")
		assert.Equal(t, 19665, p.CatalogID)
		for _, key := range []string{"__inputs", "__requires", "__elements", "id"} {
			assert.NotContains(t, p.Spec, key)
		}
		assert.Equal(t, 19665, p.Spec[grafanaComIDField])
		text := specText(t, p)
		assert.NotContains(t, text, "${DS_PROMETHEUS}")
		assert.Contains(t, text, `"uid":"prom-uid"`)
	})

	t.Run("names a catalog dashboard without a UID after its ID", func(t *testing.T) {
		t.Parallel()
		withoutUID := strings.Replace(catalogDashboard, `"uid": "k6-prom",`, "", 1)
		p := prepare(t, withoutUID, catalogSource(), func(o *installOpts) { o.Datasource = "prom-uid" })
		assert.Equal(t, "grafana-com-19665", p.UID)
	})

	t.Run("needs a UID for a file", func(t *testing.T) {
		t.Parallel()
		err := prepareErr(t, `{"title": "x", "panels": []}`, fileSource(), nil)
		require.ErrorContains(t, err, "has no uid")
		requireUsageError(t, err)
		assert.Equal(t, "named", prepare(t, `{"title": "x", "panels": []}`, fileSource(), func(o *installOpts) { o.UID = "named" }).UID)
	})

	t.Run("reads a file's revision and grafana.com ID", func(t *testing.T) {
		t.Parallel()
		for raw, want := range map[string]int{`6`: 6, `3.0`: 3, `null`: 0} {
			p := prepare(t, `{"uid": "f", "panels": [], "revision": `+raw+`}`, fileSource(), nil)
			assert.Equal(t, want, p.Revision, raw)
		}
		assert.Equal(t, 0, prepare(t, `{"uid": "f", "panels": []}`, fileSource(), nil).Revision)
		for _, raw := range []string{`"3"`, `-1`, `2.5`} {
			err := prepareErr(t, `{"uid": "f", "panels": [], "revision": `+raw+`}`, fileSource(), nil)
			require.ErrorContains(t, err, "must be a positive whole number", raw)
		}
		assert.Equal(t, 19665, prepare(t, `{"uid": "f", "panels": [], "gnetId": 19665}`, fileSource(), nil).CatalogID)
	})

	t.Run("sets the default of datasource variables", func(t *testing.T) {
		t.Parallel()
		file := `{"uid": "k6-runs", "panels": [], "templating": {"list": [{"name": "ds", "type": "datasource", "query": "prometheus"}]}}`
		p := prepare(t, file, fileSource(), func(o *installOpts) { o.Datasource = "prom-uid" })
		assert.Contains(t, specText(t, p), `"current":{"text":"prom-uid","value":"prom-uid"}`)

		mixed := `{"uid": "v", "panels": [], "templating": {"list": [
		  {"name": "prom", "type": "datasource", "query": "prometheus"}, {"name": "logs", "type": "datasource", "query": "loki"}]}}`
		require.ErrorContains(t, prepareErr(t, mixed, fileSource(), func(o *installOpts) { o.Datasource = "prom-uid" }),
			"datasource variables of different types")

		err := prepareErr(t, `{"uid": "x", "panels": []}`, fileSource(), func(o *installOpts) { o.Datasource = "prom-uid" })
		require.ErrorContains(t, err, "no datasource input or datasource variable")
	})

	t.Run("refuses library panels whose UIDs aren't Grafana UIDs", func(t *testing.T) {
		t.Parallel()
		for _, uid := range []string{"..", ".", "a/b", "a b", strings.Repeat("x", 41)} {
			dash := `{"uid": "lib", "panels": [{"libraryPanel": {"uid": "` + uid + `", "name": "P"}}]}`
			err := prepareErr(t, dash, fileSource(), nil)
			require.ErrorContains(t, err, "isn't a Grafana UID", uid)
			var detailed *gcxerrors.DetailedError
			require.ErrorAs(t, err, &detailed, "a plain error would reach people as \"Unexpected error\"")
			assert.Equal(t, "Invalid library panel UID", detailed.Summary)
			assert.Contains(t, detailed.Suggestions, "Import the dashboard in Grafana instead: Dashboards > New > Import")
		}
		valid := strings.Repeat("x", 40)
		p := prepare(t, `{"uid": "lib", "panels": [{"libraryPanel": {"uid": "`+valid+`"}}, {"libraryPanel": {"uid": "a-Z_9"}}]}`, fileSource(), nil)
		assert.Len(t, p.LibraryPanels, 2)
	})

	t.Run("lists library panels", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "lib", "panels": [
		    {"libraryPanel": {"uid": "lp1", "name": "Errors"}},
		    {"type": "row", "panels": [{"libraryPanel": {"uid": "lp2"}}, {"libraryPanel": {"uid": "lp1"}}]}],
		  "__elements": {"lp2": {"name": "Latency", "kind": 1}}}`
		p := prepare(t, dash, fileSource(), nil)
		assert.Equal(t, []libraryPanelRef{{UID: "lp1", Name: "Errors"}, {UID: "lp2", Name: "Latency"}}, p.LibraryPanels)
		assert.NotContains(t, p.Spec, "__elements")
	})
}

func TestFillInputs(t *testing.T) {
	t.Parallel()

	t.Run("uses one datasource for inputs of one type", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "ec2", "__inputs": [
		    {"name": "DS_CLOUDWATCH", "type": "datasource", "pluginId": "cloudwatch"},
		    {"name": "DS_CW_2", "type": "datasource", "pluginId": "cloudwatch"}],
		  "panels": [{"datasource": "${DS_CLOUDWATCH}"}, {"datasource": "${DS_CW_2}"}]}`
		p := prepare(t, dash, fileSource(), func(o *installOpts) { o.Datasource = "cw" })
		assert.Contains(t, specText(t, p), `"panels":[{"datasource":"cw"},{"datasource":"cw"}]`)
	})

	t.Run("needs an input for each type", func(t *testing.T) {
		t.Parallel()
		// Like grafana.com dashboard 14055: Prometheus and Loki inputs.
		dash := `{"uid": "loki-stack", "__inputs": [
		    {"name": "DS_PROMETHEUS", "type": "datasource", "pluginId": "prometheus"},
		    {"name": "DS_LOKI", "type": "datasource", "pluginId": "loki"}],
		  "panels": [{"datasource": "${DS_PROMETHEUS}"}, {"datasource": "${DS_LOKI}"}]}`
		err := prepareErr(t, dash, fileSource(), func(o *installOpts) { o.Datasource = "prom" })
		require.ErrorContains(t, err, "reads datasources of different types: DS_PROMETHEUS (a prometheus datasource), DS_LOKI (a loki datasource)")
		requireUsageError(t, err)

		err = prepareErr(t, dash, fileSource(), nil)
		require.ErrorContains(t, err, "needs a value for DS_PROMETHEUS (a prometheus datasource), DS_LOKI (a loki datasource)")

		p := prepare(t, dash, fileSource(), func(o *installOpts) { o.Datasource, o.Inputs = "prom", []string{"DS_LOKI=loki"} })
		assert.Contains(t, specText(t, p), `"panels":[{"datasource":"prom"},{"datasource":"loki"}]`)
	})

	t.Run("fills expressions with __expr__", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "alerts", "__inputs": [
		    {"name": "DS_PROMETHEUS", "type": "datasource", "pluginId": "prometheus"},
		    {"name": "DS_EXPRESSION", "type": "datasource", "pluginId": "__expr__"}],
		  "panels": [{"targets": [{"datasource": "${DS_PROMETHEUS}"}, {"datasource": "${DS_EXPRESSION}"}]}]}`
		p := prepare(t, dash, fileSource(), func(o *installOpts) { o.Datasource = "prom" })
		assert.Contains(t, specText(t, p), `[{"datasource":"prom"},{"datasource":"__expr__"}]`)

		only := `{"uid": "e", "__inputs": [{"name": "DS_EXPRESSION", "type": "datasource", "pluginId": "__expr__"}],
		  "panels": [{"datasource": "${DS_EXPRESSION}"}]}`
		assert.Contains(t, specText(t, prepare(t, only, fileSource(), nil)), `"datasource":"__expr__"`)
		require.ErrorContains(t, prepareErr(t, only, fileSource(), func(o *installOpts) { o.Datasource = "prom" }),
			"no datasource input or datasource variable", "--datasource never replaces expressions")
	})

	t.Run("needs --input for a constant without a value", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "c", "__inputs": [{"name": "VAR_PREFIX", "type": "constant", "value": ""}], "panels": [{"title": "${VAR_PREFIX}"}]}`
		require.ErrorContains(t, prepareErr(t, dash, fileSource(), nil), "needs a value for VAR_PREFIX (a constant input)")
		assert.Contains(t, specText(t, prepare(t, dash, fileSource(), func(o *installOpts) { o.Inputs = []string{"VAR_PREFIX=prod"} })), `"title":"prod"`)
	})

	t.Run("fills constants, unless an input overrides them", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "c", "__inputs": [{"name": "VAR_JOB", "type": "constant", "value": "node"}], "panels": [{"title": "${VAR_JOB}"}]}`
		assert.Contains(t, specText(t, prepare(t, dash, fileSource(), nil)), `"title":"node"`)
		assert.Contains(t, specText(t, prepare(t, dash, fileSource(), func(o *installOpts) { o.Inputs = []string{"VAR_JOB=api"} })), `"title":"api"`)
	})

	t.Run("needs --input for inputs of other types", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "o", "__inputs": [{"name": "PANEL_X", "type": "panel"}], "panels": [{"title": "${PANEL_X}"}]}`
		require.ErrorContains(t, prepareErr(t, dash, fileSource(), nil), "needs a value for PANEL_X (a panel input)")
		assert.Contains(t, specText(t, prepare(t, dash, fileSource(), func(o *installOpts) { o.Inputs = []string{"PANEL_X=y"} })), `"title":"y"`)
	})

	t.Run("lists the inputs when --input names none of them", func(t *testing.T) {
		t.Parallel()
		err := prepareErr(t, catalogDashboard, catalogSource(), func(o *installOpts) { o.Inputs = []string{"DS_LOKI=b"} })
		require.ErrorContains(t, err, "has no input named DS_LOKI. Its inputs are DS_PROMETHEUS (a prometheus datasource).")
		requireUsageError(t, err)
		require.ErrorContains(t, prepareErr(t, `{"uid": "n", "panels": []}`, fileSource(), func(o *installOpts) { o.Inputs = []string{"X=y"} }),
			"It has no inputs.")
	})

	t.Run("fills in string values only, in one pass", func(t *testing.T) {
		t.Parallel()
		dash := `{"uid": "s", "__inputs": [
		    {"name": "A", "type": "constant", "value": "${B}"}, {"name": "B", "type": "constant", "value": "b"},
		    {"name": "DS_<P&Q>", "type": "constant", "value": "html"}],
		  "panels": [{"title": "${A}", "${B}": 1, "query": "up{job=\"${job}\"}", "n": 3, "h": "${DS_<P&Q>}"}]}`
		text := specText(t, prepare(t, dash, fileSource(), nil))
		assert.Contains(t, text, `"title":"${B}"`, "filled-in values aren't filled in again")
		assert.Contains(t, text, `"${B}":1`, "object keys stay")
		assert.Contains(t, text, `up{job=\"${job}\"}`, "dashboard variables stay")
		assert.Contains(t, text, `"n":3`)
		assert.Contains(t, text, `"h":"html"`, "names with HTML characters are filled in")
	})

	t.Run("bounds how much inputs grow the dashboard", func(t *testing.T) {
		t.Parallel()
		big := strings.Repeat("x", 1<<20)
		dash := `{"uid": "big", "__inputs": [{"name": "BIG", "type": "constant", "value": "` + big + `"}],
		  "title": "` + strings.Repeat("${BIG}", 40) + `", "panels": []}`
		require.ErrorContains(t, prepareErr(t, dash, fileSource(), nil), "makes it bigger than 32 MiB")
	})
}

func specTextOf(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	spec, found, err := unstructured.NestedMap(obj.Object, "spec")
	require.NoError(t, err)
	require.True(t, found)
	data, err := json.Marshal(spec)
	require.NoError(t, err)
	return string(data)
}

func installed(revision, catalogID int, annotations, labels map[string]string) *unstructured.Unstructured {
	spec := map[string]any{"title": "k6 Prometheus"}
	if revision != 0 {
		spec["revision"] = int64(revision)
	}
	if catalogID != 0 {
		spec[grafanaComIDField] = int64(catalogID)
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "dashboard.grafana.app/v1beta1", "kind": "Dashboard",
		"metadata": map[string]any{"name": "k6-prom", "resourceVersion": "42", "generation": int64(5)},
		"spec":     spec,
	}}
	obj.SetAnnotations(annotations)
	obj.SetLabels(labels)
	return obj
}

func managedBy(kind, identity string, allowsEdits bool) map[string]string {
	annotations := map[string]string{grafanameta.AnnoKeyManagerKind: kind, grafanameta.AnnoKeyManagerIdentity: identity}
	if allowsEdits {
		annotations[grafanameta.AnnoKeyManagerAllowsEdits] = "true"
	}
	return annotations
}

func TestPlanInstall(t *testing.T) {
	t.Parallel()
	catalog := &preparedDashboard{UID: "k6-prom", Revision: 3, CatalogID: 19665}
	file := func(revision int) *preparedDashboard { return &preparedDashboard{UID: "k6-prom", Revision: revision} }
	for _, tc := range []struct {
		name           string
		existing       *unstructured.Unstructured
		p              *preparedDashboard
		source         installSource
		includeManaged bool
		want           string
		// conflict is what a confirmation to replace the dashboard says.
		conflict string
		err      string
	}{
		{name: "older revision", existing: installed(2, 19665, nil, nil), want: installUpdated},
		{name: "same revision", existing: installed(3, 19665, nil, nil), want: installUnchanged},
		{name: "newer revision", existing: installed(4, 19665, nil, nil), want: installUpdated, conflict: "has revision 4, newer than revision 3"},
		{
			name: "no installed revision", want: installUpdated,
			existing: installed(0, 0, map[string]string{grafanameta.AnnoKeyUpdatedBy: "user:ana", grafanameta.AnnoKeyUpdatedTimestamp: "2026-12-10T10:00:00Z"}, nil),
			conflict: "has no revision (last saved 2026-12-10T10:00:00Z by user:ana), so install can't tell",
		},
		{name: "another catalog dashboard", existing: installed(1, 1860, nil, nil), want: installUpdated, conflict: "holds grafana.com dashboard 1860"},
		{
			name: "a dashboard not from grafana.com", existing: installed(5, 0, nil, nil), want: installUpdated,
			conflict: "holds a dashboard that's not from grafana.com",
		},
		{
			name: "a file without a revision", existing: installed(6, 0, nil, nil), p: file(0), source: fileSource(), want: installUpdated,
			conflict: "dash.json has no revision, so install can't tell whether it's newer than revision 6",
		},
		{name: "a newer revision of a file", existing: installed(6, 0, nil, nil), p: file(7), source: fileSource(), want: installUpdated},
		{
			name: "managed by Terraform", existing: installed(1, 19665, managedBy("terraform", "workspace", false), nil),
			err: "is managed by Terraform, so install doesn't replace it",
		},
		{
			name: "managed by Terraform, which allows edits", existing: installed(1, 19665, managedBy("terraform", "workspace", true), nil),
			err: "is managed by Terraform",
		},
		{name: "managed by Git Sync", existing: installed(1, 19665, managedBy("repo", "my-repo", false), nil), err: "is managed by Git Sync"},
		{name: "managed by file provisioning", existing: installed(1, 19665, managedBy("classic-file-provisioning", "p", true), nil), err: "file provisioning"},
		{
			name: "managed by Terraform, with --include-managed", existing: installed(1, 19665, managedBy("terraform", "workspace", false), nil),
			includeManaged: true, want: installUpdated,
		},
		{name: "managed by gcx", existing: installed(2, 19665, managedBy("kubectl", "gcx", true), nil), want: installUpdated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, source := tc.p, tc.source
			if p == nil {
				p, source = catalog, catalogSource()
			}
			got, _, conflict, err := planInstall(tc.existing, p, source, tc.includeManaged)
			if tc.err != "" {
				require.ErrorContains(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			if tc.conflict == "" {
				assert.Nil(t, conflict)
				return
			}
			require.NotNil(t, conflict)
			assert.Contains(t, conflict.details, tc.conflict)
			assert.Contains(t, conflict.suggestions, "Replace it without asking: gcx dashboards install "+source.flag()+" --force")
		})
	}
}

// fakeInstallClient serves one dashboard, or none, and records writes.
type fakeInstallClient struct {
	existing   *unstructured.Unstructured
	conflict   bool
	created    *unstructured.Unstructured
	updated    *unstructured.Unstructured
	createOpts metav1.CreateOptions
	updateOpts metav1.UpdateOptions
}

func (f *fakeInstallClient) Get(_ context.Context, _ resources.Descriptor, name string, _ metav1.GetOptions) (*unstructured.Unstructured, error) {
	if f.existing == nil {
		return nil, apierrors.NewNotFound(schema.GroupResource{Group: "dashboard.grafana.app", Resource: "dashboards"}, name)
	}
	return f.existing.DeepCopy(), nil
}

func (f *fakeInstallClient) Create(_ context.Context, _ resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions) (*unstructured.Unstructured, error) {
	f.created, f.createOpts = obj.DeepCopy(), opts
	out := obj.DeepCopy()
	out.SetUID("uid-1")
	out.SetGeneration(1)
	return out, nil
}

func (f *fakeInstallClient) Update(_ context.Context, _ resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	if f.conflict {
		return nil, apierrors.NewConflict(schema.GroupResource{Group: "dashboard.grafana.app", Resource: "dashboards"}, obj.GetName(), errors.New("modified"))
	}
	f.updated, f.updateOpts = obj.DeepCopy(), opts
	out := obj.DeepCopy()
	out.SetGeneration(f.existing.GetGeneration() + 1)
	return out, nil
}

func (f *fakeInstallClient) GetMultiple(context.Context, resources.Descriptor, []string, metav1.GetOptions) ([]unstructured.Unstructured, error) {
	return nil, errors.New("not used by install")
}

func (f *fakeInstallClient) List(context.Context, resources.Descriptor, metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	return nil, errors.New("not used by install")
}

func (f *fakeInstallClient) Delete(context.Context, resources.Descriptor, string, metav1.DeleteOptions) error {
	return errors.New("not used by install")
}

// fakeGrafanaCom serves the catalog: dashboard 19665 (latest revision 3,
// with its JSON), 8 (latest revision 2, without), 7 (unpublished), and 500,
// which fails.
func fakeGrafanaCom(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/api/dashboards/19665":
			_, _ = w.Write([]byte(`{"id": 19665, "name": "k6 Prometheus", "revision": 3, "json": ` + catalogDashboard + `}`))
		case "/api/dashboards/19665/revisions/2/download":
			_, _ = w.Write([]byte(catalogDashboard))
		case "/api/dashboards/8":
			_, _ = w.Write([]byte(`{"id": 8, "revision": 2}`))
		case "/api/dashboards/8/revisions/2/download":
			_, _ = w.Write([]byte(strings.Replace(catalogDashboard, `"k6-prom"`, `"eight"`, 1)))
		case "/api/dashboards/7":
			_, _ = w.Write([]byte(`{"id": 7, "revision": 0}`))
		case "/api/dashboards/500":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

func testBinding(fc *fakeInstallClient, grafanaHost string) native.Binding {
	return native.Fixed(native.Access{
		Client: fc, Descriptor: installTestDesc(),
		Config: config.NamespacedRESTConfig{GrafanaURL: "https://stack.example", Config: rest.Config{Host: grafanaHost}},
	})
}

func runInstall(t *testing.T, deps *installDeps, args ...string) (map[string]any, string, error) {
	t.Helper()
	cmd := newInstallCommandWithDeps(deps)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetContext(context.Background())
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err != nil || !strings.Contains(strings.Join(args, " "), "-o json") {
		return nil, out.String(), err
	}
	var result map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &result), out.String())
	return result, out.String(), nil
}

// answerInstall runs install with input to answer its confirmation, and
// returns its stdout and stderr.
func answerInstall(t *testing.T, deps *installDeps, input string, args ...string) (string, string, error) {
	t.Helper()
	cmd := newInstallCommandWithDeps(deps)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(input))
	cmd.SetContext(context.Background())
	cmd.SetArgs(args)
	err := cmd.Execute()
	return out.String(), errOut.String(), err
}

func requireExitCode(t *testing.T, err error, code int) {
	t.Helper()
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	require.NotNil(t, detailed.ExitCode)
	assert.Equal(t, code, *detailed.ExitCode)
}

// pinHumanOutput selects the human text output. The install command tests
// aren't parallel: agent mode and color are process-wide.
func pinHumanOutput(t *testing.T) {
	t.Helper()
	agent.SetFlag(false)
	t.Cleanup(agent.ResetForTesting)
	oldNoColor := color.NoColor
	color.NoColor = true
	t.Cleanup(func() { color.NoColor = oldNoColor })
}

func TestInstallCommandFromGrafanaCom(t *testing.T) {
	pinHumanOutput(t)

	t.Run("creates the latest grafana.com revision with one request", func(t *testing.T) {
		srv, requests := fakeGrafanaCom(t)
		fc := &fakeInstallClient{}
		result, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--datasource", "prom-uid", "-o", "json")
		require.NoError(t, err)
		assert.EqualValues(t, 1, requests.Load())
		require.NotNil(t, fc.created)
		assert.Equal(t, metav1.FieldValidationIgnore, fc.createOpts.FieldValidation, "Grafana's strict validation rejects catalog dashboards")
		assert.Equal(t, "Installed revision 3 of grafana.com dashboard 19665 with gcx", fc.created.GetAnnotations()[annoKeyMessage])
		assert.Equal(t, "default", fc.created.GetAnnotations()[grafanameta.AnnoKeyGrantPermissions])
		assert.Equal(t, "gcx.mutation", result["type"])
		assert.Equal(t, "1", result["schema_version"])
		assert.Equal(t, "created", result["action"])
		assert.Equal(t, true, result["changed"])
		assert.Equal(t, "k6 Prometheus", result["title"])
		assert.EqualValues(t, 3, result["revision"])
		assert.Equal(t, map[string]any{"kind": "grafana.com", "id": float64(19665), "revision": float64(3)}, result["source"])
		assert.Equal(t, "https://stack.example/d/k6-prom", result["url"])
	})

	t.Run("downloads a given revision", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{}
		result, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--revision", "2", "--datasource", "p", "-o", "json")
		require.NoError(t, err)
		assert.EqualValues(t, 2, result["revision"])
	})

	t.Run("downloads the latest revision when the catalog entry has no JSON", func(t *testing.T) {
		srv, requests := fakeGrafanaCom(t)
		fc := &fakeInstallClient{}
		_, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "--grafana-com", "8", "--datasource", "p")
		require.NoError(t, err)
		assert.EqualValues(t, 2, requests.Load())
		assert.Equal(t, "eight", fc.created.GetName())
	})
}

func TestInstallCommandUpdates(t *testing.T) {
	pinHumanOutput(t)

	t.Run("updates an older revision in place, keeping its metadata", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		annotations := managedBy("kubectl", "gcx", true)
		annotations[grafanameta.AnnoKeyFolder] = "load-tests"
		annotations[grafanameta.AnnoKeySourcePath] = "dashboards/k6.json"
		annotations[grafanameta.AnnoKeyCreatedBy] = "user:1"
		annotations[grafanameta.AnnoKeyUpdatedBy] = "user:2"
		annotations[annoKeyMessage] = "an earlier save"
		labels := map[string]string{"team": "perf", grafanameta.LabelKeyDeprecatedInternalID: "42"}
		fc := &fakeInstallClient{existing: installed(2, 19665, annotations, labels)}
		result, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--datasource", "prom-uid", "-o", "json")
		require.NoError(t, err)
		require.NotNil(t, fc.updated)
		assert.Equal(t, metav1.FieldValidationIgnore, fc.updateOpts.FieldValidation)
		assert.Equal(t, "42", fc.updated.GetResourceVersion(), "updates send the current resourceVersion")
		assert.Equal(t, map[string]string{
			grafanameta.AnnoKeyManagerKind:        "kubectl",
			grafanameta.AnnoKeyManagerIdentity:    "gcx",
			grafanameta.AnnoKeyManagerAllowsEdits: "true",
			grafanameta.AnnoKeyFolder:             "load-tests",
			grafanameta.AnnoKeySourcePath:         "dashboards/k6.json",
			annoKeyMessage:                        "Installed revision 3 of grafana.com dashboard 19665 with gcx",
		}, fc.updated.GetAnnotations(), "the manager and folder stay, without what Grafana sets itself")
		assert.Equal(t, map[string]string{"team": "perf"}, fc.updated.GetLabels())
		assert.Equal(t, "updated", result["action"])
		assert.Equal(t, true, result["changed"])
		assert.EqualValues(t, 2, result["previous_revision"])
	})

	t.Run("installs the same revision again with --force", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(3, 19665, nil, nil)}
		_, out, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--datasource", "another-prom", "--force")
		require.NoError(t, err)
		require.NotNil(t, fc.updated, "--force installs it again, as the unchanged message says")
		assert.Contains(t, specTextOf(t, fc.updated), `"uid":"another-prom"`)
		assert.Contains(t, out, `dashboard "k6-prom" installed again from grafana.com dashboard 19665, revision 3`)
	})

	t.Run("refuses an empty --uid instead of installing over the original", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(2, 19665, nil, nil)}
		_, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--datasource", "prom-uid", "--uid", "")
		require.ErrorContains(t, err, "--uid is empty")
		assert.Nil(t, fc.updated)
	})

	t.Run("leaves the same revision alone", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(3, 19665, map[string]string{grafanameta.AnnoKeyFolder: "load-tests"}, nil)}
		deps := &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}
		result, _, err := runInstall(t, deps, "--grafana-com", "19665", "--datasource", "prom-uid", "-o", "json")
		require.NoError(t, err)
		assert.Nil(t, fc.updated)
		assert.Equal(t, "unchanged", result["action"])
		assert.Equal(t, false, result["changed"])

		_, out, err := runInstall(t, deps, "--grafana-com", "19665", "--datasource", "prom-uid", "--folder", "load-tests")
		require.NoError(t, err)
		assert.Nil(t, fc.updated, "the same folder isn't a change")
		assert.Contains(t, out, `dashboard "k6-prom" already has revision 3: nothing installed. To install it again, for example with another --datasource, pass --force`)
	})

	t.Run("moves the same revision to another folder", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(3, 19665, map[string]string{grafanameta.AnnoKeyFolder: "load-tests"}, nil)}
		_, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL},
			"--grafana-com", "19665", "--datasource", "prom-uid", "--folder", "archive")
		require.NoError(t, err)
		require.NotNil(t, fc.updated)
		assert.Equal(t, "archive", fc.updated.GetAnnotations()[grafanameta.AnnoKeyFolder])
	})

	t.Run("asks before replacing a dashboard it can't tell is older", func(t *testing.T) {
		t.Setenv("GCX_AUTO_APPROVE", "false")
		srv, _ := fakeGrafanaCom(t)
		edited := func() *fakeInstallClient { return &fakeInstallClient{existing: installed(0, 0, nil, nil)} }
		args := []string{"--grafana-com", "19665", "--datasource", "prom-uid"}

		fc := edited()
		out, prompt, err := answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "y\n", args...)
		require.NoError(t, err)
		assert.Contains(t, prompt, `Dashboard "k6-prom" has no revision, so install can't tell whether grafana.com dashboard 19665 is newer.`)
		assert.Contains(t, prompt, "Replace it? [y/N]", "the question goes to stderr")
		assert.NotContains(t, out, "[y/N]")
		require.NotNil(t, fc.updated)

		fc = edited()
		_, prompt, err = answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "n\n", args...)
		requireExitCode(t, err, gcxerrors.ExitCancelled)
		assert.Contains(t, prompt, "Aborted.")
		assert.Nil(t, fc.updated, "a no writes nothing")

		fc = edited()
		_, _, err = answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "", args...)
		requireUsageError(t, err)
		require.ErrorContains(t, err, "There's no interactive input to confirm replacing it.")
		require.ErrorContains(t, err, "Replace it without asking: gcx dashboards install --grafana-com 19665 --force")
		assert.Nil(t, fc.updated)

		fc = edited()
		_, prompt, err = answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "", append(args, "--force")...)
		require.NoError(t, err)
		assert.Empty(t, prompt, "--force doesn't ask")
		require.NotNil(t, fc.updated)
	})

	t.Run("replaces without asking with GCX_AUTO_APPROVE", func(t *testing.T) {
		t.Setenv("GCX_AUTO_APPROVE", "true")
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(4, 19665, nil, nil)}
		_, prompt, err := answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "",
			"--grafana-com", "19665", "--datasource", "prom-uid")
		require.NoError(t, err)
		assert.Empty(t, prompt)
		require.NotNil(t, fc.updated)
	})

	t.Run("needs --force in agent mode", func(t *testing.T) {
		t.Setenv("GCX_AUTO_APPROVE", "false")
		agent.SetFlag(true)
		t.Cleanup(func() { agent.SetFlag(false) })
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(4, 19665, nil, nil)}
		_, prompt, err := answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "y\n",
			"--grafana-com", "19665", "--datasource", "prom-uid")
		requireUsageError(t, err)
		require.ErrorContains(t, err, "In agent mode, replacing it needs --force or GCX_AUTO_APPROVE=true.")
		require.ErrorContains(t, err, "GCX_AUTO_APPROVE=true gcx dashboards install --grafana-com 19665")
		assert.Empty(t, prompt, "agent mode never waits for an answer")
		assert.Nil(t, fc.updated)

		_, _, err = answerInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "",
			"--grafana-com", "19665", "--datasource", "prom-uid", "--force")
		require.NoError(t, err)
		require.NotNil(t, fc.updated)
	})

	t.Run("replaces a dashboard another tool manages only with --include-managed", func(t *testing.T) {
		t.Setenv("GCX_AUTO_APPROVE", "true")
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(2, 19665, managedBy("terraform", "workspace", true), nil)}
		deps := &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}
		_, _, err := answerInstall(t, deps, "", "--grafana-com", "19665", "--datasource", "prom-uid", "--force")
		require.ErrorContains(t, err, "is managed by Terraform", "neither --force nor GCX_AUTO_APPROVE replaces it")
		require.ErrorContains(t, err, "gcx dashboards install --grafana-com 19665 --include-managed")
		assert.Nil(t, fc.updated)

		_, _, err = answerInstall(t, deps, "", "--grafana-com", "19665", "--datasource", "prom-uid", "--include-managed")
		require.NoError(t, err)
		require.NotNil(t, fc.updated)
		assert.Equal(t, "terraform", fc.updated.GetAnnotations()[grafanameta.AnnoKeyManagerKind], "the dashboard stays managed")
	})

	t.Run("explains a conflict", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		fc := &fakeInstallClient{existing: installed(2, 19665, nil, nil), conflict: true}
		_, _, err := runInstall(t, &installDeps{binding: testBinding(fc, ""), grafanaComURL: srv.URL}, "--grafana-com", "19665", "--datasource", "p")
		var detailed *gcxerrors.DetailedError
		require.ErrorAs(t, err, &detailed)
		assert.Equal(t, "Dashboard changed during install", detailed.Summary)
		assert.Equal(t, []string{"Run the same install command again"}, detailed.Suggestions)
		assert.True(t, apierrors.IsConflict(detailed.Parent))
	})
}

func TestInstallCommandFromFiles(t *testing.T) {
	pinHumanOutput(t)

	t.Run("installs files", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "k6-runs.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"uid": "k6-runs", "title": "k6 runs", "revision": 6, "panels": []}`), 0o600))
		fc := &fakeInstallClient{}
		result, _, err := runInstall(t, &installDeps{binding: testBinding(fc, "")}, "-f", path, "-o", "json")
		require.NoError(t, err)
		assert.Equal(t, "k6-runs", fc.created.GetName())
		assert.Equal(t, map[string]any{"kind": "file", "path": path}, result["source"])
		assert.Equal(t, "Installed revision 6 of k6-runs.json with gcx", fc.created.GetAnnotations()[annoKeyMessage],
			"the history names the file without its directory")

		yamlPath := filepath.Join(dir, "k6-runs.yaml")
		require.NoError(t, os.WriteFile(yamlPath, []byte("uid: from-yaml\ntitle: YAML\npanels: []\n"), 0o600))
		fc = &fakeInstallClient{}
		_, _, err = runInstall(t, &installDeps{binding: testBinding(fc, "")}, "-f", yamlPath)
		require.NoError(t, err)
		assert.Equal(t, "from-yaml", fc.created.GetName())
	})

	t.Run("installs from stdin", func(t *testing.T) {
		fc := &fakeInstallClient{}
		deps := &installDeps{binding: testBinding(fc, ""), stdin: strings.NewReader(`{"uid": "piped", "title": "piped", "panels": []}`)}
		_, out, err := runInstall(t, deps, "-f", "-")
		require.NoError(t, err)
		assert.Equal(t, "piped", fc.created.GetName())
		assert.Equal(t, "Installed a dashboard from stdin with gcx", fc.created.GetAnnotations()[annoKeyMessage])
		assert.Contains(t, out, `dashboard "piped" created from stdin, no revision`)
	})

	t.Run("checks library panels", func(t *testing.T) {
		grafana := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/library-elements/present" {
				_, _ = w.Write([]byte(`{"result": {"uid": "present"}}`))
				return
			}
			http.NotFound(w, r)
		}))
		t.Cleanup(grafana.Close)
		path := filepath.Join(t.TempDir(), "lib.json")
		write := func(uids ...string) {
			panels := make([]string, 0, len(uids))
			for _, uid := range uids {
				panels = append(panels, `{"libraryPanel": {"uid": "`+uid+`", "name": "Panel `+uid+`"}}`)
			}
			require.NoError(t, os.WriteFile(path, []byte(`{"uid": "lib", "panels": [`+strings.Join(panels, ",")+`]}`), 0o600))
		}

		write("present", "missing")
		fc := &fakeInstallClient{}
		_, _, err := runInstall(t, &installDeps{binding: testBinding(fc, grafana.URL)}, "-f", path)
		require.ErrorContains(t, err, `uses library panels that this stack doesn't have: "Panel missing" (missing)`)
		assert.Nil(t, fc.created)

		write("present")
		_, _, err = runInstall(t, &installDeps{binding: testBinding(fc, grafana.URL)}, "-f", path)
		require.NoError(t, err)
		assert.NotNil(t, fc.created)
	})
}

func TestInstallCommandErrors(t *testing.T) {
	pinHumanOutput(t)

	t.Run("checks the dashboard and its inputs before contacting Grafana", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		contacted := false
		binding := native.Func(func(context.Context, native.LoadOptions) (native.Access, error) {
			contacted = true
			return native.Access{}, errors.New("not reached")
		})
		_, _, err := runInstall(t, &installDeps{binding: binding, grafanaComURL: srv.URL}, "--grafana-com", "19665")
		require.ErrorContains(t, err, "needs a value for DS_PROMETHEUS")
		assert.False(t, contacted)
	})

	t.Run("reports grafana.com errors", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		deps := &installDeps{binding: testBinding(&fakeInstallClient{}, ""), grafanaComURL: srv.URL}
		_, _, err := runInstall(t, deps, "--grafana-com", "1")
		require.ErrorContains(t, err, "grafana.com dashboard 1 doesn't exist")
		_, _, err = runInstall(t, deps, "--grafana-com", "19665", "--revision", "9", "--datasource", "p")
		require.ErrorContains(t, err, "revision 9 of grafana.com dashboard 19665 doesn't exist")
		_, _, err = runInstall(t, deps, "--grafana-com", "7")
		require.ErrorContains(t, err, "has no published revision")
		_, _, err = runInstall(t, deps, "--grafana-com", "500")
		require.ErrorContains(t, err, "grafana.com returned 500 Internal Server Error for grafana.com dashboard 500")
	})

	t.Run("reports file errors", func(t *testing.T) {
		deps := &installDeps{binding: testBinding(&fakeInstallClient{}, "")}
		_, _, err := runInstall(t, deps, "-f", "./missing.json")
		require.ErrorContains(t, err, "./missing.json doesn't exist")
		requireUsageError(t, err)
		_, _, err = runInstall(t, deps, "-f", t.TempDir())
		require.ErrorContains(t, err, "could not read")
		var detailed *gcxerrors.DetailedError
		assert.NotErrorAs(t, err, &detailed, "only a missing file is a usage error")
	})

	t.Run("needs exactly one source", func(t *testing.T) {
		srv, _ := fakeGrafanaCom(t)
		deps := &installDeps{binding: testBinding(&fakeInstallClient{}, ""), grafanaComURL: srv.URL}
		_, _, err := runInstall(t, deps)
		require.ErrorContains(t, err, "--grafana-com <id> or --filename / -f <file> is required")
		_, _, err = runInstall(t, deps, "19665")
		require.ErrorContains(t, err, `unknown command "19665"`, "IDs aren't positional")
		_, _, err = runInstall(t, deps, "--grafana-com", "k6-prometheus")
		require.ErrorContains(t, err, `invalid argument "k6-prometheus" for "--grafana-com"`)
	})
}
