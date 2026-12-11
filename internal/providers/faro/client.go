package faro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/grafana-app-sdk/logging"
	"k8s.io/client-go/rest"
)

const (
	basePath               = "/api/plugin-proxy/grafana-kowalski-app/api-proxy/api/v1/app"
	appByIDPathFmt         = basePath + "/%s"
	sourcemapsPathFmt      = basePath + "/%s/sourcemaps"
	sourcemapsBatchPathFmt = basePath + "/%s/sourcemaps/batch/%s"

	sessionsBasePath         = "/api/plugin-proxy/grafana-sessionreplay-app/faro-api-proxy/api/v1/sessions"
	recordingsPathFmt        = sessionsBasePath + "/%s/recordings"
	recordingManifestPathFmt = sessionsBasePath + "/%s/recordings/%s/manifest"
	recordingSegmentPathFmt  = sessionsBasePath + "/%s/recordings/%s/segments/%s"
)

// The Frontend Observability plugin's proxy routes require these actions.
// The roles are the plugin's built-in roles that grant them.
const (
	appsWriteAction  = "grafana-kowalski-app.apps:write"
	appsWriteRole    = "Frontend Observability Editor"
	appsDeleteAction = "grafana-kowalski-app.apps:delete"
	appsDeleteRole   = "Frontend Observability Admin"

	recordingsReadAction = "grafana-sessionreplay-app.recordings:read"
	recordingsReadRole   = "Recordings Viewer"
)

// routeDenied returns err as a PluginRouteDeniedError when the plugin proxy
// refused the route, so the error names the action the route requires.
func routeDenied(err error, statusCode int, body []byte, action, role string) error {
	if providers.IsPluginRouteDenied(statusCode, body) {
		return &providers.PluginRouteDeniedError{Action: action, Role: role, Cause: err}
	}
	return err
}

// SourcemapBundle represents a sourcemap bundle from the Faro API.
type SourcemapBundle struct {
	ID      string `json:"ID"`
	Created string `json:"Created"`
	Updated string `json:"Updated"`
}

type sourcemapPage struct {
	Bundles []SourcemapBundle `json:"bundles"`
	Page    struct {
		HasNext    bool   `json:"hasNext"`
		Next       string `json:"next"`
		Limit      int    `json:"limit"`
		TotalItems int    `json:"totalItems"`
	} `json:"page"`
}

// Client is an HTTP client for the Grafana Faro API.
type Client struct {
	httpClient *http.Client
	host       string
}

// NewClient creates a new Faro client from the given REST config.
func NewClient(cfg config.NamespacedRESTConfig) (*Client, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("faro: failed to create HTTP client: %w", err)
	}
	return &Client{httpClient: httpClient, host: cfg.Host}, nil
}

// List retrieves all Faro apps.
func (c *Client) List(ctx context.Context) ([]FaroApp, error) {
	log := logging.FromContext(ctx)
	log.Debug("Listing Faro apps", "path", basePath)
	body, statusCode, err := c.doRequest(ctx, http.MethodGet, basePath, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: list apps: %w", err)
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("faro: list apps: status %d, body: %s", statusCode, string(body))
	}

	var apiApps []faroAppAPI
	if err := json.Unmarshal(body, &apiApps); err != nil {
		return nil, fmt.Errorf("faro: decode apps: %w", err)
	}

	apps := make([]FaroApp, len(apiApps))
	for i, api := range apiApps {
		apps[i] = fromAPI(api)
	}
	log.Debug("Listed Faro apps", "count", len(apps))
	return apps, nil
}

// Get retrieves a Faro app by ID.
func (c *Client) Get(ctx context.Context, id string) (*FaroApp, error) {
	path := fmt.Sprintf(appByIDPathFmt, url.PathEscape(id))

	log := logging.FromContext(ctx)
	log.Debug("Getting Faro app", "id", id, "path", path)
	body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: get app %s: %w", id, err)
	}
	// resources push creates the app only when Get reports adapter.ErrNotFound.
	if statusCode == http.StatusNotFound {
		return nil, fmt.Errorf("faro: get app %s: %w", id, adapter.ErrNotFound)
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("faro: get app %s: status %d, body: %s", id, statusCode, string(body))
	}

	var apiApp faroAppAPI
	if err := json.Unmarshal(body, &apiApp); err != nil {
		return nil, fmt.Errorf("faro: decode app: %w", err)
	}

	app := fromAPI(apiApp)
	log.Debug("Got Faro app", "id", app.ID, "name", app.Name)
	return &app, nil
}

// Create creates a new Faro app.
// After creation, the app is re-fetched via List to get complete fields (collectEndpointURL, appKey).
func (c *Client) Create(ctx context.Context, app *FaroApp) (*FaroApp, error) {
	log := logging.FromContext(ctx)
	log.Info("Creating Faro app", "name", app.Name)
	apiApp, err := app.toAPI()
	if err != nil {
		return nil, err
	}

	body, statusCode, err := c.doRequest(ctx, http.MethodPost, basePath, apiApp)
	if err != nil {
		return nil, fmt.Errorf("faro: create app: %w", err)
	}

	if statusCode == http.StatusConflict {
		return nil, fmt.Errorf("faro: create app conflict: %s", string(body))
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: create app: status %d, body: %s", statusCode, string(body))
		return nil, routeDenied(err, statusCode, body, appsWriteAction, appsWriteRole)
	}

	// After successful creation, fetch via list to get full details (collectEndpointURL, appKey).
	log.Debug("Re-fetching created app via List (create response is incomplete)")
	apps, listErr := c.List(ctx)
	if listErr == nil {
		for _, a := range apps {
			if a.Name == app.Name {
				log.Info("Created Faro app", "name", a.Name, "id", a.ID)
				return &a, nil
			}
		}
		log.Warn("Created app not found in re-fetch; falling back to create response", "name", app.Name)
	} else {
		log.Warn("Re-fetch after create failed; falling back to create response", "error", listErr)
	}

	// Fall back to decoding the create response body.
	var createdAPI faroAppAPI
	if err := json.Unmarshal(body, &createdAPI); err != nil {
		return nil, fmt.Errorf("faro: decode created app: %w", err)
	}

	created := fromAPI(createdAPI)
	log.Info("Created Faro app (from create response)", "name", created.Name, "id", created.ID)
	return &created, nil
}

// Update updates an existing Faro app by ID.
// The ID is included in both URL path and body.
func (c *Client) Update(ctx context.Context, id string, app *FaroApp) (*FaroApp, error) {
	path := fmt.Sprintf(appByIDPathFmt, url.PathEscape(id))

	log := logging.FromContext(ctx)
	log.Info("Updating Faro app", "id", id, "name", app.Name)
	// Faro API requires id in both URL path and body.
	app.ID = id
	apiApp, err := app.toAPI()
	if err != nil {
		return nil, err
	}

	body, statusCode, err := c.doRequest(ctx, http.MethodPut, path, apiApp)
	if err != nil {
		return nil, fmt.Errorf("faro: update app %s: %w", id, err)
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: update app %s: status %d, body: %s", id, statusCode, string(body))
		return nil, routeDenied(err, statusCode, body, appsWriteAction, appsWriteRole)
	}

	var updatedAPI faroAppAPI
	if err := json.Unmarshal(body, &updatedAPI); err != nil {
		return nil, fmt.Errorf("faro: decode updated app: %w", err)
	}

	updated := fromAPI(updatedAPI)
	return &updated, nil
}

// Delete deletes a Faro app by ID.
func (c *Client) Delete(ctx context.Context, id string) error {
	log := logging.FromContext(ctx)
	log.Info("Deleting Faro app", "id", id)
	path := fmt.Sprintf(appByIDPathFmt, url.PathEscape(id))

	body, statusCode, err := c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return fmt.Errorf("faro: delete app %s: %w", id, err)
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: delete app %s: status %d, body: %s", id, statusCode, string(body))
		return routeDenied(err, statusCode, body, appsDeleteAction, appsDeleteRole)
	}

	return nil
}

// ListSourcemaps retrieves sourcemaps for a Faro app.
// If limit is 0, all pages are fetched via auto-pagination (page size 100).
// If limit > 0, only a single page of that size is returned.
func (c *Client) ListSourcemaps(ctx context.Context, appID string, limit int) ([]SourcemapBundle, error) {
	log := logging.FromContext(ctx)
	log.Debug("Listing sourcemaps", "app_id", appID)

	autoPaginate := limit == 0
	if limit == 0 {
		limit = 100
	}

	var allBundles []SourcemapBundle
	nextPage := ""
	seen := map[string]struct{}{}

	for {
		path := fmt.Sprintf(sourcemapsPathFmt, url.PathEscape(appID))

		q := url.Values{}
		q.Set("limit", strconv.Itoa(limit))
		if nextPage != "" {
			q.Set("page", nextPage)
		}
		path += "?" + q.Encode()

		log.Debug("Fetching sourcemap page", "app_id", appID, "path", path)
		body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("faro: list sourcemaps for app %s: %w", appID, err)
		}

		if statusCode >= 400 {
			return nil, fmt.Errorf("faro: list sourcemaps for app %s: status %d, body: %s", appID, statusCode, string(body))
		}

		var page sourcemapPage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("faro: decode sourcemap page: %w", err)
		}

		allBundles = append(allBundles, page.Bundles...)

		if !autoPaginate || !page.Page.HasNext {
			break
		}
		// A page that claims more results without a usable cursor, or hands
		// back any cursor we already followed (including a longer A->B->A
		// cycle), would otherwise re-request pages forever while allBundles
		// grows without bound.
		if _, dup := seen[page.Page.Next]; dup || page.Page.Next == "" || page.Page.Next == nextPage {
			return nil, fmt.Errorf("faro: list sourcemaps for app %s: server reported another page but returned no new page token", appID)
		}
		seen[page.Page.Next] = struct{}{}
		nextPage = page.Page.Next
	}

	log.Debug("Listed sourcemaps", "app_id", appID, "count", len(allBundles))
	return allBundles, nil
}

// DeleteSourcemaps deletes sourcemap bundles for a Faro app.
func (c *Client) DeleteSourcemaps(ctx context.Context, appID string, bundleIDs []string) error {
	// Escape each ID on its own: the comma between IDs is the batch separator
	// and must stay literal, while a comma inside an ID is escaped.
	escaped := make([]string, len(bundleIDs))
	for i, id := range bundleIDs {
		escaped[i] = url.PathEscape(id)
	}
	path := fmt.Sprintf(sourcemapsBatchPathFmt, url.PathEscape(appID), strings.Join(escaped, ","))

	log := logging.FromContext(ctx)
	log.Info("Deleting sourcemap bundles", "app_id", appID, "bundle_count", len(bundleIDs))

	body, statusCode, err := c.doRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return fmt.Errorf("faro: delete sourcemaps for app %s: %w", appID, err)
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: delete sourcemaps for app %s: status %d, body: %s", appID, statusCode, string(body))
		return routeDenied(err, statusCode, body, appsDeleteAction, appsDeleteRole)
	}

	return nil
}

const (
	replayRecordingsPageSize = 50
	replayRecordingsMaxPages = 100
)

// ListRecordings retrieves every recording for a session using pagination.
func (c *Client) ListRecordings(ctx context.Context, appID, sessionID string) ([]RecordingListItem, error) {
	log := logging.FromContext(ctx)
	log.Debug("Listing recordings", "app_id", appID, "session_id", sessionID)

	var allItems []RecordingListItem
	nextPage := ""
	seenPages := map[string]struct{}{}
	hasNext := false

	for range replayRecordingsMaxPages {
		path := fmt.Sprintf(recordingsPathFmt, url.PathEscape(sessionID))

		q := url.Values{}
		q.Set("app_id", appID)
		q.Set("limit", strconv.Itoa(replayRecordingsPageSize))
		if nextPage != "" {
			if _, ok := seenPages[nextPage]; ok {
				return nil, fmt.Errorf("faro: list recordings for session %s: repeated pagination cursor %q", sessionID, nextPage)
			}
			seenPages[nextPage] = struct{}{}
			q.Set("page", nextPage)
		}
		path += "?" + q.Encode()

		log.Debug("Fetching recordings page", "app_id", appID, "session_id", sessionID, "path", path)
		body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return nil, fmt.Errorf("faro: list recordings for session %s: %w", sessionID, err)
		}

		if statusCode >= 400 {
			err := fmt.Errorf("faro: list recordings for session %s: status %d, body: %s", sessionID, statusCode, string(body))
			return nil, routeDenied(err, statusCode, body, recordingsReadAction, recordingsReadRole)
		}

		var page SessionRecordingsListResponse
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("faro: decode recordings page: %w", err)
		}

		allItems = append(allItems, page.Items...)

		hasNext = page.Page.HasNext
		if !hasNext {
			break
		}
		if page.Page.Next == "" {
			return nil, fmt.Errorf("faro: list recordings for session %s: missing next pagination cursor", sessionID)
		}
		nextPage = page.Page.Next
	}
	if hasNext {
		return nil, fmt.Errorf("faro: list recordings for session %s reached the %d-page safety cap with more pages available; recording list is incomplete", sessionID, replayRecordingsMaxPages)
	}

	log.Debug("Listed recordings", "app_id", appID, "session_id", sessionID, "count", len(allItems))
	return allItems, nil
}

// GetManifest retrieves the manifest for a recording.
func (c *Client) GetManifest(ctx context.Context, appID, sessionID, recordingID string) (*RecordingManifestResponse, error) {
	path := fmt.Sprintf(recordingManifestPathFmt, url.PathEscape(sessionID), url.PathEscape(recordingID))

	q := url.Values{}
	q.Set("app_id", appID)
	path += "?" + q.Encode()

	log := logging.FromContext(ctx)
	log.Debug("Getting recording manifest", "app_id", appID, "session_id", sessionID, "recording_id", recordingID, "path", path)
	body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: get manifest for recording %s: %w", recordingID, err)
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: get manifest for recording %s: status %d, body: %s", recordingID, statusCode, string(body))
		return nil, routeDenied(err, statusCode, body, recordingsReadAction, recordingsReadRole)
	}

	var manifest RecordingManifestResponse
	if err := json.Unmarshal(body, &manifest); err != nil {
		return nil, fmt.Errorf("faro: decode manifest: %w", err)
	}

	log.Debug("Got recording manifest", "recording_id", recordingID, "segments", len(manifest.Segments))
	return &manifest, nil
}

// GetSegment retrieves a single segment's events.
func (c *Client) GetSegment(ctx context.Context, appID, sessionID, recordingID, segmentID string) (*RecordingSegmentResponse, error) {
	path := fmt.Sprintf(recordingSegmentPathFmt, url.PathEscape(sessionID), url.PathEscape(recordingID), url.PathEscape(segmentID))

	q := url.Values{}
	q.Set("app_id", appID)
	path += "?" + q.Encode()

	log := logging.FromContext(ctx)
	log.Debug("Getting recording segment", "app_id", appID, "session_id", sessionID, "recording_id", recordingID, "segment_id", segmentID, "path", path)
	body, statusCode, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("faro: get segment %s for recording %s: %w", segmentID, recordingID, err)
	}

	if statusCode >= 400 {
		err := fmt.Errorf("faro: get segment %s for recording %s: status %d, body: %s", segmentID, recordingID, statusCode, string(body))
		return nil, routeDenied(err, statusCode, body, recordingsReadAction, recordingsReadRole)
	}

	var segment RecordingSegmentResponse
	if err := json.Unmarshal(body, &segment); err != nil {
		return nil, fmt.Errorf("faro: decode segment: %w", err)
	}

	log.Debug("Got recording segment", "segment_id", segmentID, "events", len(segment.Events))
	return &segment, nil
}

// doRequest builds and executes an HTTP request, returning the response body, status code, and error.
func (c *Client) doRequest(ctx context.Context, method, path string, payload any) ([]byte, int, error) {
	var bodyReader io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request body: %w", err)
		}
		bodyReader = bytes.NewReader(data)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.host+path, bodyReader)
	if err != nil {
		return nil, 0, fmt.Errorf("create request: %w", err)
	}

	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	log := logging.FromContext(ctx)
	log.Debug("HTTP request", "method", method, "url", c.host+path)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("execute request: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("read response body: %w", err)
	}

	log.Debug("HTTP response", "method", method, "path", path, "status", resp.StatusCode, "body_bytes", len(body))
	return body, resp.StatusCode, nil
}
