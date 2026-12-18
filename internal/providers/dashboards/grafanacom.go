package dashboards

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
)

// defaultGrafanaComURL is where the public dashboard catalog
// (https://grafana.com/grafana/dashboards/) serves dashboards from. Its API
// needs no credentials, and gcx sends none.
const defaultGrafanaComURL = "https://grafana.com"

// maxDashboardBytes bounds a downloaded or read dashboard, and how much
// filling in its inputs can grow it.
const maxDashboardBytes = 32 << 20

// grafanaComClient reads dashboards from the grafana.com catalog.
type grafanaComClient struct {
	baseURL string
	http    *http.Client
}

func newGrafanaComClient(ctx context.Context, baseURL string) *grafanaComClient {
	if baseURL == "" {
		baseURL = defaultGrafanaComURL
	}
	return &grafanaComClient{baseURL: strings.TrimRight(baseURL, "/"), http: httputils.NewDefaultClient(ctx)}
}

// fetch returns the dashboard JSON of a revision of a catalog dashboard, and
// that revision. Revision 0 is the latest, which the catalog entry includes,
// so it takes one request.
func (c *grafanaComClient) fetch(ctx context.Context, id, revision int) ([]byte, int, error) {
	if revision > 0 {
		data, err := c.get(ctx, fmt.Sprintf("/api/dashboards/%d/revisions/%d/download", id, revision),
			fmt.Sprintf("revision %d of grafana.com dashboard %d", revision, id))
		return data, revision, err
	}
	what := fmt.Sprintf("grafana.com dashboard %d", id)
	data, err := c.get(ctx, fmt.Sprintf("/api/dashboards/%d", id), what)
	if err != nil {
		return nil, 0, err
	}
	var entry struct {
		Revision int             `json:"revision"`
		JSON     json.RawMessage `json:"json"`
	}
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, 0, fmt.Errorf("unexpected response from grafana.com for %s: %w", what, err)
	}
	if entry.Revision <= 0 {
		return nil, 0, installError(gcxerrors.ExitGeneralError, "No published revision",
			what+" has no published revision to install.",
			"Pick another dashboard at https://grafana.com/grafana/dashboards/")
	}
	if trimmed := bytes.TrimSpace(entry.JSON); len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed, entry.Revision, nil
	}
	// Older catalog entries may not include the JSON: download the revision.
	return c.fetch(ctx, id, entry.Revision)
}

func (c *grafanaComClient) get(ctx context.Context, path, what string) ([]byte, error) {
	u, err := url.Parse(c.baseURL + path)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("could not reach grafana.com for %s: %w", what, err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotFound:
		return nil, installError(gcxerrors.ExitGeneralError, "grafana.com dashboard not found",
			what+" doesn't exist.", "Check the ID and revision at https://grafana.com/grafana/dashboards/")
	case res.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("grafana.com returned %s for %s: try again later", res.Status, what)
	}
	data, err := httputils.ReadResponseBody(res.Body, maxDashboardBytes)
	if err != nil {
		return nil, fmt.Errorf("could not read %s: %w", what, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("grafana.com returned an empty response for %s", what)
	}
	return data, nil
}
