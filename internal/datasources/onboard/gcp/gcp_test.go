package gcp_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	dsclient "github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const saEmail = "sa@proj-1.iam.gserviceaccount.com"

func testKey(t *testing.T, tokenURI string) *gcp.ServiceAccountKey {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	require.NoError(t, err)
	doc, err := json.Marshal(map[string]string{
		"type":         "service_account",
		"project_id":   "proj-1",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email": saEmail,
		"token_uri":    tokenURI,
	})
	require.NoError(t, err)
	k, err := gcp.ParseServiceAccountKey(doc)
	require.NoError(t, err)
	return k
}

type fakeConfig struct {
	bigQueryStatus  int
	moreDatasets    bool // datasets response has a next page
	projects        int  // projects visible to the key
	projectsStatus  int
	projectRequests atomic.Int32
	// denied projects get 403 from Monitoring and BigQuery.
	denied map[string]bool
}

func fakeGCP(t *testing.T, cfg *fakeConfig) gcp.Endpoints {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		// Like GCP, only issue a token the Monitoring API accepts when the
		// signed assertion asks for a Monitoring scope.
		parts := strings.Split(r.FormValue("assertion"), ".")
		assert.Len(t, parts, 3)
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		assert.NoError(t, err)
		var claims struct {
			Scope string `json:"scope"`
		}
		assert.NoError(t, json.Unmarshal(payload, &claims))
		tok := "tok-no-monitoring"
		if strings.Contains(" "+claims.Scope+" ", " https://www.googleapis.com/auth/monitoring.read ") {
			tok = "tok"
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"access_token":%q,"token_type":"Bearer","expires_in":3600}`, tok)
	})
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer tok") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			h(w, r)
		}
	}
	deny := func(w http.ResponseWriter, r *http.Request) bool {
		if !cfg.denied[r.PathValue("project")] {
			return false
		}
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"message":"Permission denied"}}`))
		return true
	}
	mux.HandleFunc("GET /v3/projects/{project}/metricDescriptors", authed(func(w http.ResponseWriter, r *http.Request) {
		if deny(w, r) {
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"message":"Request had insufficient authentication scopes."}}`))
			return
		}
		_, _ = w.Write([]byte(`{"metricDescriptors":[]}`))
	}))
	mux.HandleFunc("GET /bigquery/v2/projects/{project}/datasets", authed(func(w http.ResponseWriter, r *http.Request) {
		if deny(w, r) {
			return
		}
		if r.PathValue("project") != "proj-1" {
			_, _ = w.Write([]byte(`{"datasets":[]}`))
			return
		}
		if cfg.bigQueryStatus != 0 && cfg.bigQueryStatus != http.StatusOK {
			w.WriteHeader(cfg.bigQueryStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"BigQuery API has not been used in project proj-1"}}`))
			return
		}
		assert.Equal(t, strconv.Itoa(gcp.MaxDatasetsListed), r.URL.Query().Get("maxResults"))
		next := ""
		if cfg.moreDatasets {
			next = "p2"
		}
		_, _ = fmt.Fprintf(w, `{"datasets":[{"datasetReference":{"datasetId":"a"},"location":"US"}],"nextPageToken":%q}`, next)
	}))
	mux.HandleFunc("GET /v3/projects:search", authed(func(w http.ResponseWriter, r *http.Request) {
		cfg.projectRequests.Add(1)
		if cfg.projectsStatus != 0 {
			w.WriteHeader(cfg.projectsStatus)
			_, _ = w.Write([]byte(`{"error":{"message":"Cloud Resource Manager API has not been used"}}`))
			return
		}
		size, _ := strconv.Atoi(r.URL.Query().Get("pageSize"))
		offset, _ := strconv.Atoi(r.URL.Query().Get("pageToken"))
		n := min(size, cfg.projects-offset)
		next := ""
		if offset+n < cfg.projects {
			next = strconv.Itoa(offset + n)
		}
		projects := strings.TrimSuffix(strings.Repeat(`{},`, n), ",")
		_, _ = fmt.Fprintf(w, `{"projects":[%s],"nextPageToken":%q}`, projects, next)
	}))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return gcp.Endpoints{Monitoring: srv.URL, BigQuery: srv.URL, ResourceManager: srv.URL}
}

func tokenURI(ep gcp.Endpoints) string { return ep.Monitoring + "/token" }

func TestDiscover(t *testing.T) {
	cfg := &fakeConfig{projects: 1200}
	ep := fakeGCP(t, cfg)

	d, err := gcp.Discover(context.Background(), testKey(t, tokenURI(ep)), "proj-1", nil, ep)
	require.NoError(t, err)

	assert.True(t, d.CloudMonitoring.Available)
	assert.True(t, d.BigQuery.Available)
	assert.Equal(t, []gcp.BigQueryDataset{{ID: "a", Location: "US"}}, d.Datasets)
	assert.False(t, d.DatasetsTruncated)
	assert.Equal(t, gcp.ProjectCount{Count: 1200}, d.Projects)
	assert.Equal(t, "1200", d.Projects.String())
}

func TestDiscoverCapsDatasets(t *testing.T) {
	ep := fakeGCP(t, &fakeConfig{moreDatasets: true})

	d, err := gcp.Discover(context.Background(), testKey(t, tokenURI(ep)), "proj-1", nil, ep)
	require.NoError(t, err)

	assert.True(t, d.DatasetsTruncated)
	assert.Len(t, d.Datasets, 1, "only the first page is fetched")
}

func TestDiscoverStopsCountingProjects(t *testing.T) {
	cfg := &fakeConfig{projects: 100_000}
	ep := fakeGCP(t, cfg)

	d, err := gcp.Discover(context.Background(), testKey(t, tokenURI(ep)), "proj-1", nil, ep)
	require.NoError(t, err)

	assert.Equal(t, gcp.ProjectCount{Count: gcp.MaxProjectsCounted, AtLeast: true}, d.Projects)
	assert.Equal(t, "5000+", d.Projects.String())
	assert.EqualValues(t, 10, cfg.projectRequests.Load(), "stops paging at the cap")
}

func TestDiscoverReportsServiceErrors(t *testing.T) {
	ep := fakeGCP(t, &fakeConfig{bigQueryStatus: http.StatusForbidden, projectsStatus: http.StatusForbidden})
	key := testKey(t, tokenURI(ep))

	d, err := gcp.Discover(context.Background(), key, "proj-1", nil, ep)
	require.NoError(t, err)

	assert.True(t, d.CloudMonitoring.Available)
	assert.False(t, d.BigQuery.Available)
	assert.Equal(t, "HTTP 403: BigQuery API has not been used in project proj-1", d.BigQuery.Error)
	assert.Equal(t, "unknown", d.Projects.String())
	assert.Len(t, gcp.BuildManifests(d, key), 1)
}

func TestBuildManifests(t *testing.T) {
	key := testKey(t, "https://oauth2.googleapis.com/token")
	d := &gcp.Discovery{
		ProjectID:       "proj-1",
		CloudMonitoring: gcp.ServiceStatus{Available: true},
		BigQuery:        gcp.ServiceStatus{Available: true},
	}

	ms := gcp.BuildManifests(d, key)
	require.Len(t, ms, 2)

	cm := ms[0]
	assert.Equal(t, "stackdriver.datasource.grafana.app/v0alpha1", cm.APIVersion)
	assert.Regexp(t, `^gcp-cloudmonitoring-sa-[0-9a-f]{8}$`, cm.Metadata.Name)
	assert.Equal(t, "Google Cloud Monitoring ("+saEmail+")", cm.Spec.Title)
	assert.Equal(t, map[string]any{
		"defaultProject":     "proj-1",
		"authenticationType": "jwt",
		"clientEmail":        saEmail,
		"tokenUri":           "https://oauth2.googleapis.com/token",
	}, cm.Spec.JSONData)
	assert.Equal(t, key.PrivateKey, cm.Secure["privateKey"].Create)

	bq := ms[1]
	assert.Equal(t, "grafana-bigquery-datasource", bq.PluginType())
	assert.Regexp(t, `^gcp-bigquery-sa-[0-9a-f]{8}$`, bq.Metadata.Name)

	// The private key reaches Grafana only as a secure value.
	ds := bq.ToDatasource()
	assert.Equal(t, key.PrivateKey, ds.SecureJSONData["privateKey"])
	for _, v := range ds.JSONData {
		assert.NotEqual(t, key.PrivateKey, v)
	}
}

func TestManifestUIDs(t *testing.T) {
	d := &gcp.Discovery{ProjectID: "p", CloudMonitoring: gcp.ServiceStatus{Available: true}}
	uidFor := func(email, project string) string {
		k := testKey(t, "https://oauth2.googleapis.com/token")
		k.ClientEmail = email
		d.ProjectID = project
		return gcp.BuildManifests(d, k)[0].Metadata.Name
	}

	a := uidFor("grafana@proj-a.iam.gserviceaccount.com", "proj-a")
	assert.Equal(t, a, uidFor("grafana@proj-a.iam.gserviceaccount.com", "other"), "default project does not change the UID")
	assert.NotEqual(t, a, uidFor("grafana@proj-b.iam.gserviceaccount.com", "proj-a"), "same local name, different account")

	long := uidFor("a-very-long-service-account-name-that-goes-on@proj.iam.gserviceaccount.com", "p")
	assert.LessOrEqual(t, len(long), 40)
	assert.Regexp(t, `^[a-zA-Z0-9_-]+$`, long)
}

func TestPlan(t *testing.T) {
	key := testKey(t, "https://oauth2.googleapis.com/token")
	d := &gcp.Discovery{ProjectID: "proj-1", CloudMonitoring: gcp.ServiceStatus{Available: true}}
	m := gcp.BuildManifests(d, key)[0]

	elsewhere := &dsclient.Datasource{UID: "manual", Name: "My CM", Type: "stackdriver",
		JSONData: map[string]any{"clientEmail": strings.ToUpper(saEmail)}}

	for name, tc := range map[string]struct {
		existing []*dsclient.Datasource
		adopt    bool
		action   gcp.Action
		uid      string
	}{
		"nothing exists": {action: gcp.ActionCreate, uid: m.Metadata.Name},
		"created by onboarding": {
			existing: []*dsclient.Datasource{{UID: m.Metadata.Name, Type: "stackdriver"}},
			action:   gcp.ActionUpdate, uid: m.Metadata.Name,
		},
		"same account set up elsewhere": {
			existing: []*dsclient.Datasource{elsewhere},
			action:   gcp.ActionSkip, uid: "manual",
		},
		"same account set up elsewhere, adopt": {
			existing: []*dsclient.Datasource{elsewhere},
			adopt:    true, action: gcp.ActionAdopt, uid: "manual",
		},
		"other account, other project": {
			existing: []*dsclient.Datasource{{UID: "x", Type: "stackdriver", JSONData: map[string]any{"clientEmail": "other@p.iam.gserviceaccount.com", "defaultProject": "proj-2"}}},
			action:   gcp.ActionCreate, uid: m.Metadata.Name,
		},
		"other account, same project": {
			existing: []*dsclient.Datasource{{UID: "ui-made", Type: "stackdriver", JSONData: map[string]any{"clientEmail": "dfsdfsg", "defaultProject": "proj-1"}}},
			action:   gcp.ActionSkip, uid: "ui-made",
		},
		"same project and same account on different datasources prefers the account": {
			existing: []*dsclient.Datasource{
				{UID: "by-project", Type: "stackdriver", JSONData: map[string]any{"defaultProject": "proj-1"}},
				elsewhere,
			},
			action: gcp.ActionSkip, uid: "manual",
		},
		"same account, other plugin": {
			existing: []*dsclient.Datasource{{UID: "x", Type: "grafana-bigquery-datasource", JSONData: map[string]any{"clientEmail": saEmail}}},
			action:   gcp.ActionCreate, uid: m.Metadata.Name,
		},
	} {
		t.Run(name, func(t *testing.T) {
			steps := gcp.Plan([]*dsclient.DataSourceManifest{m}, tc.existing, key, tc.adopt)
			require.Len(t, steps, 1)
			assert.Equal(t, tc.action, steps[0].Action)
			assert.Equal(t, tc.uid, steps[0].UID)
		})
	}

	adopted := gcp.Plan([]*dsclient.DataSourceManifest{m}, []*dsclient.Datasource{elsewhere}, key, true)[0]
	assert.Equal(t, "My CM", adopted.Name, "adopting keeps the existing name")
}

func TestParseServiceAccountKeyRejectsInvalid(t *testing.T) {
	for name, doc := range map[string]string{
		"not json":      `nope`,
		"wrong type":    `{"type":"authorized_user","client_email":"a","private_key":"k"}`,
		"missing email": `{"type":"service_account","private_key":"k"}`,
		"missing key":   `{"type":"service_account","client_email":"a"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := gcp.ParseServiceAccountKey([]byte(doc))
			assert.Error(t, err)
		})
	}
}

func TestSetupSteps(t *testing.T) {
	keyFile := gcp.DefaultKeyFile("proj-1", "grafana")
	assert.Equal(t, "~/.config/gcx/keys/grafana-proj-1.json", keyFile)
	steps := gcp.SetupSteps([]string{"proj-1"}, "grafana", keyFile)
	require.Len(t, steps, 5)

	var all []string
	for _, s := range steps {
		assert.NotEmpty(t, s.Issue)
		all = append(all, s.Commands...)
	}
	joined := strings.Join(all, "\n")
	for _, want := range []string{
		"gcloud services enable monitoring.googleapis.com bigquery.googleapis.com cloudresourcemanager.googleapis.com --project proj-1",
		"gcloud iam service-accounts describe grafana@proj-1.iam.gserviceaccount.com --project proj-1 >/dev/null 2>&1 || gcloud iam service-accounts create grafana --project proj-1",
		"gcloud iam service-accounts keys list --iam-account grafana@proj-1.iam.gserviceaccount.com --managed-by user",
		"--member serviceAccount:grafana@proj-1.iam.gserviceaccount.com --role roles/monitoring.viewer",
		"--role roles/bigquery.dataViewer",
		"--role roles/bigquery.jobUser",
		"--role roles/browser",
		"mkdir -p -m 700 ~/.config/gcx/keys",
		"gcloud iam service-accounts keys create ~/.config/gcx/keys/grafana-proj-1.json --iam-account grafana@proj-1.iam.gserviceaccount.com",
		"chmod 600 ~/.config/gcx/keys/grafana-proj-1.json",
		"gcx datasources onboard gcp --key-file ~/.config/gcx/keys/grafana-proj-1.json --project proj-1 --dry-run",
	} {
		assert.Contains(t, joined, want)
	}
}

func TestFollowUps(t *testing.T) {
	ok := gcp.ServiceStatus{Available: true}
	for name, tc := range map[string]struct {
		d     gcp.Discovery
		issue string
		cmds  []string
	}{
		"nothing missing": {d: gcp.Discovery{CloudMonitoring: ok, BigQuery: ok, Projects: gcp.ProjectCount{Count: 3}}},
		"api disabled": {
			d:     gcp.Discovery{CloudMonitoring: ok, BigQuery: gcp.ServiceStatus{Status: 403, Error: "HTTP 403: BigQuery API has not been used in project proj-1 before or it is disabled."}, Projects: gcp.ProjectCount{Count: 1}},
			issue: "BigQuery: the bigquery.googleapis.com API is disabled",
			cmds:  []string{"gcloud services enable bigquery.googleapis.com --project proj-1"},
		},
		"missing role": {
			d:     gcp.Discovery{CloudMonitoring: gcp.ServiceStatus{Status: 403, Error: "HTTP 403: Permission monitoring.metricDescriptors.list denied"}, BigQuery: ok, Projects: gcp.ProjectCount{Count: 1}},
			issue: "Cloud Monitoring: " + saEmail + " lacks access",
			cmds:  []string{"gcloud projects add-iam-policy-binding proj-1 --member serviceAccount:" + saEmail + " --role roles/monitoring.viewer --condition None"},
		},
		"no projects found": {
			d:     gcp.Discovery{CloudMonitoring: ok, BigQuery: ok},
			issue: "Project search found no projects",
			cmds:  []string{"gcloud projects add-iam-policy-binding proj-1 --member serviceAccount:" + saEmail + " --role roles/browser --condition None"},
		},
		"key rejected": {
			d:     gcp.Discovery{CloudMonitoring: gcp.ServiceStatus{Status: 401, Error: "HTTP 401"}, BigQuery: ok, Projects: gcp.ProjectCount{Count: 1}},
			issue: "GCP rejected the key",
		},
	} {
		t.Run(name, func(t *testing.T) {
			tc.d.ProjectID = "proj-1"
			steps := gcp.FollowUps(&tc.d, saEmail)
			if tc.issue == "" {
				assert.Empty(t, steps)
				return
			}
			require.Len(t, steps, 1)
			assert.Contains(t, steps[0].Issue, tc.issue)
			for _, c := range tc.cmds {
				assert.Contains(t, steps[0].Commands, c)
			}
		})
	}
}

func TestFollowUpsFromRealErrors(t *testing.T) {
	ep := fakeGCP(t, &fakeConfig{bigQueryStatus: http.StatusForbidden, projects: 1})
	key := testKey(t, tokenURI(ep))

	d, err := gcp.Discover(context.Background(), key, "proj-1", nil, ep)
	require.NoError(t, err)

	steps := gcp.FollowUps(d, key.Identity())
	require.Len(t, steps, 1)
	assert.Equal(t, []string{"gcloud services enable bigquery.googleapis.com --project proj-1"}, steps[0].Commands)
}

func TestResultFollowUp(t *testing.T) {
	key := testKey(t, "https://oauth2.googleapis.com/token")
	d := &gcp.Discovery{ProjectID: "proj-1", BigQuery: gcp.ServiceStatus{Available: true}}
	bq := gcp.BuildManifests(d, key)[0]

	assert.Nil(t, gcp.ResultFollowUp(gcp.Step{Manifest: bq, Action: gcp.ActionCreate, UID: "u"}, "OK", ""))
	assert.Nil(t, gcp.ResultFollowUp(gcp.Step{Manifest: bq, Action: gcp.ActionCreate, UID: "u"}, "", ""), "dry run has no health")

	skip := gcp.ResultFollowUp(gcp.Step{Manifest: bq, Action: gcp.ActionSkip, Reason: "already exists; pass --adopt"}, "", "")
	require.NotNil(t, skip)
	assert.Equal(t, "already exists; pass --adopt", skip.Issue)

	bad := gcp.ResultFollowUp(gcp.Step{Manifest: bq, Action: gcp.ActionCreate, UID: "u"}, "ERROR", "Access Denied")
	require.NotNil(t, bad)
	assert.Contains(t, bad.Issue, "health check is ERROR: Access Denied")
	assert.Contains(t, bad.Issue, "roles/bigquery.jobUser")
	assert.Equal(t, []string{"gcx datasources health u"}, bad.Commands)
}

func TestValidateProjectID(t *testing.T) {
	for _, ok := range []string{"sriram-dev", "my-project-123", "abcdef"} {
		require.NoError(t, gcp.ValidateProjectID(ok), ok)
	}
	for in, hint := range map[string]string{
		"":                      "required",
		"123456789012":          "project number",
		"My Project":            "not a project ID",
		"ab":                    "not a project ID",
		"project-":              "not a project ID",
		"1project":              "not a project ID",
		"UPPER-case-proj":       "not a project ID",
		strings.Repeat("a", 31): "not a project ID",
	} {
		err := gcp.ValidateProjectID(in)
		require.Error(t, err, in)
		assert.Contains(t, err.Error(), hint, in)
	}
}

func TestProjects(t *testing.T) {
	ps, err := gcp.Projects("team-a", []string{"team-b", " team-a ", "team-b", "team-c"})
	require.NoError(t, err)
	assert.Equal(t, []string{"team-a", "team-b", "team-c"}, ps, "default first, deduplicated")

	_, err = gcp.Projects("team-a", []string{"Team B"})
	require.ErrorContains(t, err, `--grant-project "Team B"`)

	// The first --grant-project can become the default, so it is checked too.
	_, err = gcp.Projects("Bad Name", nil)
	require.ErrorContains(t, err, `project "Bad Name"`)

	many := make([]string, gcp.MaxProjects)
	for i := range many {
		many[i] = fmt.Sprintf("project-%03d", i)
	}
	_, err = gcp.Projects("team-a", many)
	assert.ErrorContains(t, err, "grant the roles on a folder")
}

func TestSetupStepsMultiProject(t *testing.T) {
	steps := gcp.SetupSteps([]string{"team-a", "team-b"}, "grafana", "k.json")
	var all []string
	for _, s := range steps {
		all = append(all, s.Commands...)
	}
	joined := strings.Join(all, "\n")
	email := "grafana@team-a.iam.gserviceaccount.com"

	assert.Contains(t, steps[1].Issue, "in project team-a")
	assert.Contains(t, joined, "gcloud iam service-accounts create grafana --project team-a")
	assert.NotContains(t, joined, "service-accounts create grafana --project team-b")
	for _, p := range []string{"team-a", "team-b"} {
		for _, role := range []string{"roles/monitoring.viewer", "roles/bigquery.dataViewer", "roles/browser"} {
			assert.Contains(t, joined, "add-iam-policy-binding "+p+" --member serviceAccount:"+email+" --role "+role, p+" "+role)
		}
	}
	assert.Contains(t, joined, "add-iam-policy-binding team-a --member serviceAccount:"+email+" --role roles/bigquery.jobUser")
	assert.NotContains(t, joined, "add-iam-policy-binding team-b --member serviceAccount:"+email+" --role roles/bigquery.jobUser", "queries are billed to the default project only")
	assert.Contains(t, joined, "--project team-a --grant-project team-b --dry-run")
}

func TestDiscoverOtherProjects(t *testing.T) {
	ep := fakeGCP(t, &fakeConfig{projects: 3, denied: map[string]bool{"proj-3": true}})
	key := testKey(t, tokenURI(ep))

	d, err := gcp.Discover(context.Background(), key, "proj-1", []string{"proj-2", "proj-3"}, ep)
	require.NoError(t, err)

	require.Len(t, d.OtherProjects, 2)
	assert.Equal(t, "proj-2", d.OtherProjects[0].ProjectID, "order is kept")
	assert.True(t, d.OtherProjects[0].CloudMonitoring.Available)
	assert.True(t, d.OtherProjects[0].BigQuery.Available)
	assert.False(t, d.OtherProjects[1].CloudMonitoring.Available)
	assert.False(t, d.OtherProjects[1].BigQuery.Available)

	steps := gcp.FollowUps(d, key.Identity())
	require.Len(t, steps, 2)
	assert.Contains(t, steps[0].Commands, "gcloud projects add-iam-policy-binding proj-3 --member serviceAccount:"+saEmail+" --role roles/monitoring.viewer --condition None")
	assert.Contains(t, steps[1].Commands, "gcloud projects add-iam-policy-binding proj-3 --member serviceAccount:"+saEmail+" --role roles/bigquery.dataViewer --condition None")
	assert.Len(t, gcp.BuildManifests(d, key), 2, "still one datasource per service")
}
