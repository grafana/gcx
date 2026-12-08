package gcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/grafana/gcx/internal/httputils"
	"golang.org/x/sync/errgroup"
)

const (
	// MaxDatasetsListed bounds the BigQuery sample: datasets are shown, not
	// configured, so listing a whole large project would only cost time.
	MaxDatasetsListed = 100
	// MaxProjectsCounted bounds the reachable-project count, so a key with
	// org-wide access does not page through the whole organization.
	MaxProjectsCounted = 5000
	projectsPageSize   = 500
)

// Endpoints are the GCP API base URLs. Tests point them at a fake server.
type Endpoints struct {
	Monitoring      string
	BigQuery        string
	ResourceManager string
}

// DefaultEndpoints are the public GCP API endpoints. Use this in production.
func DefaultEndpoints() Endpoints {
	return Endpoints{
		Monitoring:      "https://monitoring.googleapis.com",
		BigQuery:        "https://bigquery.googleapis.com",
		ResourceManager: "https://cloudresourcemanager.googleapis.com",
	}
}

// Discovery is what the credential can reach. A check that fails carries its
// error instead of failing the whole discovery.
type Discovery struct {
	// ProjectID is the default project of the datasources.
	ProjectID       string            `json:"projectId" yaml:"projectId"`
	CloudMonitoring ServiceStatus     `json:"cloudMonitoring" yaml:"cloudMonitoring"`
	BigQuery        ServiceStatus     `json:"bigQuery" yaml:"bigQuery"`
	Datasets        []BigQueryDataset `json:"datasets,omitempty" yaml:"datasets,omitempty"`
	// DatasetsTruncated is set when the project has more than MaxDatasetsListed datasets.
	DatasetsTruncated bool `json:"datasetsTruncated,omitempty" yaml:"datasetsTruncated,omitempty"`
	// Projects counts the projects the credential can see. One datasource
	// queries all of them; nothing is created per project.
	Projects ProjectCount `json:"projects" yaml:"projects"`
	// OtherProjects is the access to each --grant-project, checked so a
	// missing grant shows up before someone queries that project.
	OtherProjects []ProjectAccess `json:"otherProjects,omitempty" yaml:"otherProjects,omitempty"`
}

// ProjectAccess is what the credential can use in one project.
type ProjectAccess struct {
	ProjectID       string        `json:"projectId" yaml:"projectId"`
	CloudMonitoring ServiceStatus `json:"cloudMonitoring" yaml:"cloudMonitoring"`
	BigQuery        ServiceStatus `json:"bigQuery" yaml:"bigQuery"`
}

// maxConcurrentProjectChecks bounds the per-project fan-out.
const maxConcurrentProjectChecks = 4

// ServiceStatus reports whether a service is usable with the credential.
type ServiceStatus struct {
	Available bool   `json:"available" yaml:"available"`
	Error     string `json:"error,omitempty" yaml:"error,omitempty"`
	// Status is the HTTP status of the failed check, 0 for transport errors.
	Status int `json:"-" yaml:"-"`
}

func failed(err error) ServiceStatus {
	s := ServiceStatus{Error: err.Error()}
	if ae, ok := errors.AsType[*APIError](err); ok {
		s.Status = ae.Status
	}
	return s
}

// BigQueryDataset is one dataset in the default project.
type BigQueryDataset struct {
	ID       string `json:"id" yaml:"id"`
	Location string `json:"location" yaml:"location"`
}

// ProjectCount is the number of projects visible to the credential.
type ProjectCount struct {
	Count int `json:"count" yaml:"count"`
	// AtLeast is set when counting stopped at MaxProjectsCounted.
	AtLeast bool   `json:"atLeast,omitempty" yaml:"atLeast,omitempty"`
	Error   string `json:"error,omitempty" yaml:"error,omitempty"`
	Status  int    `json:"-" yaml:"-"`
}

func (p ProjectCount) String() string {
	switch {
	case p.Error != "":
		return "unknown"
	case p.AtLeast:
		return fmt.Sprintf("%d+", p.Count)
	default:
		return strconv.Itoa(p.Count)
	}
}

// Discover checks which supported services the credential can use, with
// project as the default project, and its access to each of others.
func Discover(ctx context.Context, cred Credential, project string, others []string, ep Endpoints) (*Discovery, error) {
	client, err := cred.HTTPClient(ctx, httputils.NewDefaultClient(ctx))
	if err != nil {
		return nil, err
	}
	d := &Discovery{ProjectID: project}

	d.CloudMonitoring = checkMonitoring(ctx, client, ep.Monitoring, project)

	datasets, truncated, err := listDatasets(ctx, client, ep.BigQuery, project)
	if err != nil {
		d.BigQuery = failed(err)
	} else {
		d.BigQuery.Available = true
		d.Datasets, d.DatasetsTruncated = datasets, truncated
	}

	d.Projects = countProjects(ctx, client, ep.ResourceManager)

	d.OtherProjects = make([]ProjectAccess, len(others))
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(maxConcurrentProjectChecks)
	for i, p := range others {
		g.Go(func() error {
			_, _, err := listDatasetsN(gctx, client, ep.BigQuery, p, 1)
			bq := ServiceStatus{Available: err == nil}
			if err != nil {
				bq = failed(err)
			}
			d.OtherProjects[i] = ProjectAccess{
				ProjectID:       p,
				CloudMonitoring: checkMonitoring(gctx, client, ep.Monitoring, p),
				BigQuery:        bq,
			}
			return nil
		})
	}
	_ = g.Wait() // checks record their own errors
	return d, nil
}

func checkMonitoring(ctx context.Context, client *http.Client, base, project string) ServiceStatus {
	u := fmt.Sprintf("%s/v3/projects/%s/metricDescriptors?pageSize=1", base, url.PathEscape(project))
	if err := getJSON(ctx, client, u, nil); err != nil {
		return failed(err)
	}
	return ServiceStatus{Available: true}
}

// listDatasets returns at most MaxDatasetsListed datasets in one request.
func listDatasets(ctx context.Context, client *http.Client, base, project string) ([]BigQueryDataset, bool, error) {
	return listDatasetsN(ctx, client, base, project, MaxDatasetsListed)
}

func listDatasetsN(ctx context.Context, client *http.Client, base, project string, n int) ([]BigQueryDataset, bool, error) {
	u := fmt.Sprintf("%s/bigquery/v2/projects/%s/datasets?maxResults=%d", base, url.PathEscape(project), n)
	var resp struct {
		Datasets []struct {
			DatasetReference struct {
				DatasetID string `json:"datasetId"`
			} `json:"datasetReference"`
			Location string `json:"location"`
		} `json:"datasets"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := getJSON(ctx, client, u, &resp); err != nil {
		return nil, false, err
	}
	out := make([]BigQueryDataset, 0, len(resp.Datasets))
	for _, ds := range resp.Datasets {
		out = append(out, BigQueryDataset{ID: ds.DatasetReference.DatasetID, Location: ds.Location})
	}
	return out, resp.NextPageToken != "", nil
}

// countProjects pages through projects:search until MaxProjectsCounted.
func countProjects(ctx context.Context, client *http.Client, base string) ProjectCount {
	var pc ProjectCount
	pageToken := ""
	for {
		u := fmt.Sprintf("%s/v3/projects:search?pageSize=%d", base, projectsPageSize)
		if pageToken != "" {
			u += "&pageToken=" + url.QueryEscape(pageToken)
		}
		var resp struct {
			Projects      []json.RawMessage `json:"projects"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := getJSON(ctx, client, u, &resp); err != nil {
			s := failed(err)
			return ProjectCount{Error: s.Error, Status: s.Status}
		}
		pc.Count += len(resp.Projects)
		if resp.NextPageToken == "" {
			return pc
		}
		if pc.Count >= MaxProjectsCounted {
			pc.AtLeast = true
			return pc
		}
		pageToken = resp.NextPageToken
	}
}

func getJSON(ctx context.Context, client *http.Client, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return apiError(resp.StatusCode, body)
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal(body, v)
}

// APIError is a failed Google API call.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Status, e.Message)
}

// apiError extracts the message from a Google API error body.
func apiError(status int, body []byte) error {
	var e struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	return &APIError{Status: status, Message: e.Error.Message}
}
