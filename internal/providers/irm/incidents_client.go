package irm

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/resources/adapter"
	"k8s.io/client-go/rest"
)

// ErrNotFound wraps adapter.ErrNotFound so the adapter layer can detect
// not-found and fall through to Create during push upsert.
var ErrNotFound = fmt.Errorf("incident: %w", adapter.ErrNotFound)

const (
	// incidentBasePath is the documented versioned base path of the IRM
	// Incident API (IncidentsService, ActivityService).
	incidentBasePath = "/api/plugins/grafana-irm-app/resources/api/v1"
	// incidentLegacyBasePath is the unversioned base path. SeveritiesService
	// and IncidentContextService are not part of the documented v1 API and
	// 404 under the /v1 prefix — they only respond here.
	incidentLegacyBasePath = "/api/plugins/grafana-irm-app/resources/api"

	incCreatePath = incidentBasePath + "/IncidentsService.CreateIncident"

	// The IRM API has one operation per mutable field: CreateIncident ignores
	// the severity of the request body, and there is no combined update
	// method. The method names are held apart from the base path, because
	// updateIncidentField tries the versioned base path first and the
	// unversioned one second.
	incGetMethod            = "IncidentsService.GetIncident"
	incUpdateStatusMethod   = "IncidentsService.UpdateStatus"
	incUpdateSeverityMethod = "IncidentsService.UpdateSeverity"
	incUpdateTitleMethod    = "IncidentsService.UpdateTitle"

	incQueryPath = incidentBasePath + "/IncidentsService.QueryIncidentPreviews"
	actQueryPath = incidentBasePath + "/ActivityService.QueryActivity"
	actAddPath   = incidentBasePath + "/ActivityService.AddActivity"
	sevGetPath   = incidentLegacyBasePath + "/SeveritiesService.GetOrgSeverities"
	ctxQueryPath = incidentLegacyBasePath + "/IncidentContextService.QueryIncidentContext"
	// IntegrationService is likewise not part of the documented v1 API and
	// is served from the unversioned base path.
	hookRunsPath = incidentLegacyBasePath + "/IntegrationService.GetHookRuns"
)

// pirFileURLField is the hook-run metadata field holding the document URL.
const pirFileURLField = "fileURL"

// pirHookRank ranks the hooks that copy a post-incident review template into a
// document, and reports 0 for every other hook. PIRs are optional and only the
// Google Workspace integration creates them, so these are the only hook runs
// that can carry a PIR link. copyTemplate outranks copyFile: it is the
// PIR-specific hook, where copyFile is the older general file copy.
func pirHookRank(hookID string) int {
	switch hookID {
	case "grate.googleworkspace.copyTemplate":
		return 2
	case "grate.google.copyFile":
		return 1
	default:
		return 0
	}
}

// pirURL returns the PIR document URL a hook run recorded, or "" if it is not
// a PIR-creating hook or recorded no link. The fileURL field is what IRM's PIR
// bookmarks read; metadata.url is the same value on a full run and covers a
// partial one that recorded only the URL. Restricting this to PIR hooks matters
// for that fallback: other integrations put their Slack, Meet and GitHub links
// in the very same field.
func pirURL(run HookRun) string {
	if pirHookRank(run.HookID) == 0 || run.Metadata == nil {
		return ""
	}
	for _, f := range run.Metadata.Fields {
		if f.Key == pirFileURLField && f.Value != "" {
			return f.Value
		}
	}
	return run.Metadata.URL
}

// pirURLFromHookRuns returns the PIR document URL for an incident, or "" when
// it has no PIR document. An incident can carry several PIR links — both hooks
// ran, or one was re-run — and the API returns hook runs unordered, so the most
// recent one wins and equal timestamps fall back to hook rank and then to the
// URL itself. That keeps repeated calls for one incident in agreement.
func pirURLFromHookRuns(runs []HookRun) string {
	candidates := make([]HookRun, 0, len(runs))
	for _, run := range runs {
		if pirURL(run) != "" {
			candidates = append(candidates, run)
		}
	}
	if len(candidates) == 0 {
		return ""
	}

	slices.SortFunc(candidates, func(a, b HookRun) int {
		if c := time.Time(b.LastRun).Compare(time.Time(a.LastRun)); c != 0 {
			return c
		}
		if c := cmp.Compare(pirHookRank(b.HookID), pirHookRank(a.HookID)); c != 0 {
			return c
		}
		return cmp.Compare(pirURL(a), pirURL(b))
	})
	return pirURL(candidates[0])
}

// Client is an HTTP client for the Grafana IRM Incidents API.
type IncidentClient struct {
	httpClient *http.Client
	host       string
}

// NewClient creates a new incidents client from the given REST config.
func NewIncidentClient(cfg config.NamespacedRESTConfig) (*IncidentClient, error) {
	httpClient, err := rest.HTTPClientFor(&cfg.Config)
	if err != nil {
		return nil, fmt.Errorf("failed to create HTTP client: %w", err)
	}
	return &IncidentClient{httpClient: httpClient, host: cfg.Host}, nil
}

// incidentsMaxPageSize is the documented maximum for IncidentPreviewsQuery.limit.
const incidentsMaxPageSize = 100

// quoteIncidentQueryValue wraps a value for the incident query-string
// language, which requires quoting for values containing spaces.
func quoteIncidentQueryValue(v string) string {
	return `"` + v + `"`
}

func isIncidentStatusFilter(s string) bool {
	return s == "active" || s == "resolved"
}

func incidentLabelValue(l IncidentLabel) string {
	if l.Label != "" {
		return l.Label
	}
	return l.Value
}

func incidentMatchesLabel(labels []IncidentLabel, filter string) bool {
	key, value, keyed := strings.Cut(filter, ":")
	for _, l := range labels {
		labelValue := incidentLabelValue(l)
		if labelValue == filter {
			return true
		}
		if keyed && key != "" && value != "" && l.Key == key && labelValue == value {
			return true
		}
	}
	return false
}

func incidentMatchesLabels(labels []IncidentLabel, filters []string) bool {
	for _, f := range filters {
		if !incidentMatchesLabel(labels, f) {
			return false
		}
	}
	return true
}

// buildIncidentQueryString compiles the structured filters into a single
// incident query-string-language expression. A non-empty query.QueryString is
// used verbatim (raw escape hatch) and the structured filters are ignored.
//
// Terms are juxtaposed, which the language treats as AND; values within the
// multi-valued statuses filter are ORed with or(...) so that two statuses
// match either, not both at once. Verified live against QueryIncidentPreviews.
func buildIncidentQueryString(query IncidentQuery) string {
	if query.QueryString != "" {
		return query.QueryString
	}

	var terms []string
	if len(query.Statuses) > 0 {
		statusTerms := make([]string, len(query.Statuses))
		for i, s := range query.Statuses {
			statusTerms[i] = "status:" + s
		}
		if len(statusTerms) == 1 {
			terms = append(terms, statusTerms[0])
		} else {
			// or(...) — match any of the statuses; juxtaposition would AND
			// them and match nothing.
			terms = append(terms, "or("+strings.Join(statusTerms, " ")+")")
		}
	}
	if query.Severity != "" {
		terms = append(terms, "severity:"+quoteIncidentQueryValue(query.Severity))
	}
	return strings.Join(terms, " ")
}

// validateIncidentQuery rejects filter values the incident query-string
// language cannot express: a status outside the supported enum, or a severity
// containing a double quote. A raw query string is the complete server-side
// expression, so structured fields are ignored and not validated.
func validateIncidentQuery(query IncidentQuery) error {
	if query.QueryString != "" {
		return nil
	}
	for _, s := range query.Statuses {
		if !isIncidentStatusFilter(s) {
			return fmt.Errorf("incidents: invalid status %q: must be active or resolved", s)
		}
	}
	if strings.Contains(query.Severity, `"`) {
		return fmt.Errorf("incidents: invalid severity %q: the incident query-string language cannot express values containing double quotes", query.Severity)
	}
	return nil
}

// incidentPreviewFilter enforces the bounds QueryIncidentPreviews has no fields
// for: the createdTime window (dateFrom inclusive, dateTo exclusive) and label
// matching. A zero from/to disables that side of the window; empty labels
// disables label matching.
type incidentPreviewFilter struct {
	from, to    time.Time
	newestFirst bool
	labels      []string
}

// classify reports whether a preview should be kept (first result) and whether
// paging can stop early because the newest-first crawl has passed the
// from-bound (second result); when stop is true, keep is always false.
func (f incidentPreviewFilter) classify(p IncidentPreview) (bool, bool) {
	created := time.Time(p.CreatedTime)
	if created.IsZero() {
		// A preview without a createdTime cannot be placed in the requested
		// window, so date-bounded queries exclude it.
		if !f.from.IsZero() || !f.to.IsZero() {
			return false, false
		}
		return f.matchesLabels(p), false
	}
	if !f.from.IsZero() && created.Before(f.from) {
		return false, f.newestFirst
	}
	if !f.to.IsZero() && !created.Before(f.to) {
		return false, false
	}
	return f.matchesLabels(p), false
}

func (f incidentPreviewFilter) matchesLabels(p IncidentPreview) bool {
	if len(f.labels) == 0 {
		return true
	}
	return incidentMatchesLabels(p.Labels, f.labels)
}

// List queries incident previews with the given parameters, following the
// response cursor until query.Limit incidents are collected or the server
// reports no more pages. A non-positive query.Limit defaults to 100.
//
// QueryIncidentPreviews has no structured filter fields: statuses and severity
// are compiled into the query-string language. Label and date bounds are
// enforced here against returned previews: labels are matched as either plain
// label text or key:value pairs, and createdTime uses dateFrom inclusive and
// dateTo exclusive. Because that matching is client-side, a highly selective
// label or date filter can page through the full history before collecting
// query.Limit results.
func (c *IncidentClient) List(ctx context.Context, query IncidentQuery) ([]Incident, error) {
	if err := validateIncidentQuery(query); err != nil {
		return nil, err
	}

	if query.Limit <= 0 {
		query.Limit = 100
	}
	if query.OrderDirection == "" {
		query.OrderDirection = "DESC"
	}
	if query.OrderField == "" {
		query.OrderField = "createdTime"
	}

	wire := incidentPreviewsQuery{
		OrderDirection: query.OrderDirection,
		OrderField:     query.OrderField,
		QueryString:    buildIncidentQueryString(query),
	}

	var from, to time.Time
	if query.DateFrom != nil {
		from = time.Time(*query.DateFrom)
	}
	if query.DateTo != nil {
		to = time.Time(*query.DateTo)
	}
	labelFiltered := query.QueryString == "" && len(query.IncidentLabels) > 0
	filter := incidentPreviewFilter{
		from: from,
		to:   to,
		// With the default createdTime-descending order, every incident after
		// the first one older than `from` is older too, so paging can stop
		// early.
		newestFirst: query.OrderDirection == "DESC" && query.OrderField == "createdTime",
	}
	if labelFiltered {
		filter.labels = query.IncidentLabels
	}
	clientFiltered := !from.IsZero() || !to.IsZero() || labelFiltered

	limit := query.Limit
	var (
		all      []Incident
		cursor   *IncidentCursor
		pastFrom bool
	)
	for {
		if clientFiltered {
			// Client-side filters can discard any number of previews, so a
			// page can contribute anywhere from zero to all of its previews.
			// Fetch full pages to keep the crawl towards the bounds short;
			// the result is truncated to limit below.
			wire.Limit = incidentsMaxPageSize
		} else {
			wire.Limit = min(limit-len(all), incidentsMaxPageSize)
		}
		resp, err := c.queryIncidentPreviews(ctx, wire, cursor)
		if err != nil {
			return nil, err
		}

		for _, preview := range resp.IncidentPreviews {
			keep, stop := filter.classify(preview)
			if stop {
				// Newest-first crawl passed the from-bound; no later preview
				// can fall in range.
				pastFrom = true
				break
			}
			if keep {
				all = append(all, preview.ToIncident())
			}
		}

		if len(all) >= limit {
			return all[:limit], nil
		}
		if pastFrom || !*resp.Cursor.HasMore {
			return all, nil
		}
		// The API contract is to pass previously returned cursor values back
		// as-is.
		cursor = &resp.Cursor
	}
}

// Get returns a single incident by ID.
func (c *IncidentClient) Get(ctx context.Context, id string) (*Incident, error) {
	body, err := json.Marshal(map[string]string{"incidentID": id})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal get request: %w", err)
	}

	resp, err := c.doIncidentMethod(ctx, incGetMethod, body)
	if err != nil {
		return nil, fmt.Errorf("incidents: get %s: %w", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("incidents: get %s: %w", id, ErrNotFound)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result struct {
		Incident Incident `json:"incident"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode get response: %w", err)
	}

	if result.Incident.IncidentID == "" {
		return nil, fmt.Errorf("incidents: get %s: %w", id, ErrNotFound)
	}

	return &result.Incident, nil
}

// Create creates a new incident and returns the created incident.
//
// CreateIncident ignores both severity and severityID of the request body:
// every incident starts at the default severity. Severity is the first column
// of any incident report, so a caller that cannot set it cannot provision
// reporting by severity. UpdateSeverity is the only route, and it takes the
// label, not the identifier. The label resolves before the create call,
// because the IRM API cannot delete an incident that a later step abandons.
func (c *IncidentClient) Create(ctx context.Context, inc *Incident) (*Incident, error) {
	if inc.Description != "" {
		return nil, errors.New("incidents: create: spec.description is read-only; remove it from the manifest before creating the incident")
	}

	label, err := c.resolveSeverityLabel(ctx, inc)
	if err != nil {
		return nil, err
	}

	req := createIncidentRequest{
		Title:          inc.Title,
		Status:         inc.Status,
		IsDrill:        inc.IsDrill,
		Labels:         inc.Labels,
		IncidentType:   inc.IncidentType,
		FieldGroupUUID: inc.FieldGroupUUID,
	}
	if req.Status == "" {
		req.Status = "active"
	}
	if req.Labels == nil {
		req.Labels = []IncidentLabel{}
	}

	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal create request: %w", err)
	}

	resp, err := c.doRequest(ctx, incCreatePath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: create: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result createIncidentResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode create response: %w", err)
	}

	created := &result.Incident
	if label == "" || strings.EqualFold(created.Severity, label) {
		return created, nil
	}

	updated, err := c.UpdateSeverity(ctx, created.IncidentID, label)
	if err != nil {
		// The incident exists at the default severity, and the IRM API has no
		// delete method. The caller needs the identifier to repair it.
		return created, fmt.Errorf(
			"incidents: create: incident %s exists, but the severity update failed: %w: run `gcx irm incidents update %s --severity %q` to set the severity",
			created.IncidentID, err, created.IncidentID, label)
	}
	return updated, nil
}

// resolveSeverityLabel returns the canonical severity label that the caller
// asked for. It resolves both accepted inputs against the organization list
// before a write. This prevents an unknown label from becoming a successful
// no-op on a backend that accepts it with status 200.
//
// A hand-written spec.severityID has precedence when it is not empty. A pulled
// manifest carries spec.severity alone because the read removes severityID.
// An empty result means that the caller asked for no severity.
func (c *IncidentClient) resolveSeverityLabel(ctx context.Context, inc *Incident) (string, error) {
	if inc.SeverityID == "" && inc.Severity == "" {
		return "", nil
	}

	severities, err := c.GetSeverities(ctx)
	if err != nil {
		return "", fmt.Errorf("incidents: resolve severity: %w", err)
	}
	if inc.SeverityID != "" {
		for _, s := range severities {
			if s.SeverityID == inc.SeverityID {
				return s.DisplayLabel, nil
			}
		}
		return "", fmt.Errorf("incidents: unknown severityID %q, run `gcx irm incidents severities list` for the valid values", inc.SeverityID)
	}

	for _, s := range severities {
		if strings.EqualFold(s.DisplayLabel, inc.Severity) {
			return s.DisplayLabel, nil
		}
	}
	return "", fmt.Errorf("incidents: unknown severity %q, run `gcx irm incidents severities list` for the valid values", inc.Severity)
}

// UpdateSeverity sets the severity of an incident and returns the updated
// incident. severity is the display label, not the identifier.
func (c *IncidentClient) UpdateSeverity(ctx context.Context, id, severity string) (*Incident, error) {
	req := updateSeverityRequest{IncidentID: id, Severity: severity}
	return c.updateIncidentField(ctx, incUpdateSeverityMethod, id, req, "update severity")
}

// UpdateTitle sets the title of an incident and returns the updated incident.
func (c *IncidentClient) UpdateTitle(ctx context.Context, id, title string) (*Incident, error) {
	req := updateTitleRequest{IncidentID: id, Title: title}
	return c.updateIncidentField(ctx, incUpdateTitleMethod, id, req, "update title")
}

// Update applies the three fields that the IRM API exposes as their own
// operation: the status, the title, and the severity. The API has no single
// update method, so each field costs one call. gcx reads the incident first,
// then skips each field that the caller left empty or that already matches
// the server. Nothing enforces the required fields of the schema on push, so
// a manifest without a status must not send an empty status.
//
// The resources push pipeline reads the incident before it calls Update to
// select create or update. Update cannot reuse that value through the
// TypedCRUD contract, so a push reads the incident a second time here.
//
// Update drops every other field of inc, because the IRM API has no update
// operation for it: a pushed manifest that changes labels, incidentType,
// isDrill or fieldGroupUUID leaves those values on the server. A non-empty
// description change is rejected because the field is read-only through gcx.
//
// The second result names the fields that reached the server. An empty list
// means the incident already matched the request.
//
// A call that fails after an earlier call succeeded leaves the incident
// between the two states. Update then returns no incident, and an error that
// names the fields it did apply.
func (c *IncidentClient) Update(ctx context.Context, id string, inc *Incident) (*Incident, []string, error) {
	current, err := c.Get(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if inc.Description != "" && inc.Description != current.Description {
		return nil, nil, errors.New("incidents: update: spec.description is read-only; remove the changed value from the manifest before updating the incident")
	}

	// The resolve reads the severity list of the organization, and writes
	// nothing. It runs before the first write, because the IRM API cannot undo
	// a write that a later step abandons: a manifest with an unknown
	// spec.severityID then costs no half-applied incident.
	label, err := c.resolveSeverityLabel(ctx, inc)
	if err != nil {
		return nil, nil, err
	}

	var applied []string
	// fail builds the error of a half-applied update: it names the fields that
	// reached the server before the failure.
	fail := func(field string, err error) error {
		if len(applied) == 0 {
			return err
		}
		return fmt.Errorf("incidents: update %s: gcx applied the %s, but the %s update failed: %w",
			id, strings.Join(applied, " and the "), field, err)
	}

	if inc.Status != "" && !strings.EqualFold(current.Status, inc.Status) {
		updated, err := c.UpdateStatus(ctx, id, inc.Status)
		if err != nil {
			return nil, nil, fail("status", err)
		}
		current = updated
		applied = append(applied, "status")
	}

	if inc.Title != "" && inc.Title != current.Title {
		updated, err := c.UpdateTitle(ctx, id, inc.Title)
		if err != nil {
			return nil, nil, fail("title", err)
		}
		current = updated
		applied = append(applied, "title")
	}

	if label != "" && !strings.EqualFold(current.Severity, label) {
		updated, err := c.UpdateSeverity(ctx, id, label)
		if err != nil {
			return nil, nil, fail("severity", err)
		}
		current = updated
		applied = append(applied, "severity")
	}

	current.updatedFields = applied
	return current, applied, nil
}

// updateIncidentField posts a single-field update to IncidentsService and
// returns the updated incident.
//
// IncidentsService answers on the versioned base path. A Grafana build that
// predates that path answers on the unversioned one, so a 404 on the first
// path retries on the second. If both update paths return 404, Get determines
// whether the incident is missing or the update operation is unavailable.
func (c *IncidentClient) updateIncidentField(ctx context.Context, method, id string, req any, description string) (*Incident, error) {
	data, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal %s request: %w", description, err)
	}

	resp, err := c.doIncidentMethod(ctx, method, data)
	if err != nil {
		return nil, fmt.Errorf("incidents: %s: %w", description, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		if _, getErr := c.Get(ctx, id); getErr != nil {
			if errors.Is(getErr, ErrNotFound) {
				return nil, fmt.Errorf("incidents: %s %s: %w", description, id, ErrNotFound)
			}
			return nil, fmt.Errorf("incidents: %s %s: verify incident after both API paths returned 404: %w", description, id, getErr)
		}
		return nil, fmt.Errorf("incidents: %s %s: operation is unavailable on the versioned and unversioned API paths", description, id)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result updateStatusResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode %s response: %w", description, err)
	}
	return &result.Incident, nil
}

// doIncidentMethod posts to an IncidentsService method. A 404 retries the
// unversioned base path so Get and the field-update methods support the same
// Grafana builds. The caller owns and must close the response body.
func (c *IncidentClient) doIncidentMethod(ctx context.Context, method string, data []byte) (*http.Response, error) {
	resp, err := c.doRequest(ctx, incidentBasePath+"/"+method, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusNotFound {
		return resp, nil
	}

	resp.Body.Close()
	return c.doRequest(ctx, incidentLegacyBasePath+"/"+method, bytes.NewReader(data))
}

// UpdateStatus updates an incident's status and returns the updated incident.
func (c *IncidentClient) UpdateStatus(ctx context.Context, id, status string) (*Incident, error) {
	req := updateStatusRequest{IncidentID: id, Status: status}
	return c.updateIncidentField(ctx, incUpdateStatusMethod, id, req, "update status")
}

// QueryActivity retrieves the activity timeline for an incident.
func (c *IncidentClient) QueryActivity(ctx context.Context, incidentID string, limit int) ([]ActivityItem, error) {
	if limit <= 0 {
		limit = 50
	}

	body, err := json.Marshal(map[string]any{
		"query": map[string]any{
			"incidentID":     incidentID,
			"limit":          limit,
			"orderDirection": "ASC",
		},
	})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal activity request: %w", err)
	}

	resp, err := c.doRequest(ctx, actQueryPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: query activity for %s: %w", incidentID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result struct {
		ActivityItems []ActivityItem `json:"activityItems"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode activity response: %w", err)
	}

	return result.ActivityItems, nil
}

// AddActivity adds an activity note to an incident.
func (c *IncidentClient) AddActivity(ctx context.Context, incidentID, body string) error {
	reqBody, err := json.Marshal(map[string]string{
		"incidentID":   incidentID,
		"activityKind": "userNote",
		"body":         body,
	})
	if err != nil {
		return fmt.Errorf("incidents: marshal add activity request: %w", err)
	}

	resp, err := c.doRequest(ctx, actAddPath, bytes.NewReader(reqBody))
	if err != nil {
		return fmt.Errorf("incidents: add activity to %s: %w", incidentID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return providers.HandleErrorResponse(resp)
	}

	return nil
}

// QueryIncidentContext returns the contexts (alert groups, dashboards, …)
// attached to an incident. Additional fields on query — Type, Status,
// AlertGroupID, etc. — narrow the result; only IncidentID is required.
func (c *IncidentClient) QueryIncidentContext(ctx context.Context, query IncidentContextQuery) ([]IncidentContext, error) {
	if query.IncidentID == "" {
		return nil, errors.New("incidents: QueryIncidentContext: incidentID is required")
	}

	body, err := json.Marshal(queryIncidentContextRequest{Query: query})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal context query: %w", err)
	}

	resp, err := c.doRequest(ctx, ctxQueryPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: query context for %s: %w", query.IncidentID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result queryIncidentContextResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode context response: %w", err)
	}

	return result.IncidentContexts, nil
}

// GetSeverities retrieves the organization's severity levels.
func (c *IncidentClient) GetSeverities(ctx context.Context) ([]Severity, error) {
	body, err := json.Marshal(map[string]any{})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal severities request: %w", err)
	}

	resp, err := c.doRequest(ctx, sevGetPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: get severities: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result struct {
		Severities []Severity `json:"severities"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode severities response: %w", err)
	}

	return result.Severities, nil
}

// GetHookRuns returns the integration hook runs recorded against an incident.
func (c *IncidentClient) GetHookRuns(ctx context.Context, incidentID string) ([]HookRun, error) {
	if incidentID == "" {
		return nil, errors.New("incidents: GetHookRuns: incidentID is required")
	}

	body, err := json.Marshal(getHookRunsRequest{IncidentID: incidentID})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal hook runs request: %w", err)
	}

	resp, err := c.doRequest(ctx, hookRunsPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: get hook runs for %s: %w", incidentID, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result getHookRunsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode hook runs response: %w", err)
	}
	// The API can report failure in-band on a 200 response.
	if result.Error != "" {
		return nil, fmt.Errorf("incidents: get hook runs for %s: %s", incidentID, result.Error)
	}

	return result.HookRuns, nil
}

// GetPIRURL resolves the post-incident review document URL for an incident.
// The URL is not part of the incident payload: it is recorded on the hook run
// of the integration that created the PIR. Returns "" when there is no PIR.
func (c *IncidentClient) GetPIRURL(ctx context.Context, incidentID string) (string, error) {
	runs, err := c.GetHookRuns(ctx, incidentID)
	if err != nil {
		return "", err
	}
	return pirURLFromHookRuns(runs), nil
}

// queryIncidentPreviews fetches a single page. cursor is nil for the first
// page and the previously returned cursor for subsequent pages. Custom field
// values and incident channels are always requested so previews carry the
// same optional data the full incidents used to.
func (c *IncidentClient) queryIncidentPreviews(ctx context.Context, query incidentPreviewsQuery, cursor *IncidentCursor) (*queryIncidentPreviewsResponse, error) {
	body, err := json.Marshal(queryIncidentPreviewsRequest{
		Query:                    query,
		Cursor:                   cursor,
		IncludeCustomFieldValues: true,
		IncludeIncidentChannels:  true,
	})
	if err != nil {
		return nil, fmt.Errorf("incidents: marshal query request: %w", err)
	}

	resp, err := c.doRequest(ctx, incQueryPath, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("incidents: query: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, providers.HandleErrorResponse(resp)
	}

	var result queryIncidentPreviewsResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, fmt.Errorf("incidents: decode query response: %w", err)
	}
	// The API can report failure in-band on a 200 response.
	if result.Error != "" {
		return nil, fmt.Errorf("incidents: query: %s", result.Error)
	}
	// A malformed page must not turn a partial list into a successful result.
	switch {
	case result.IncidentPreviews == nil:
		return nil, errors.New("incidents: query: missing incidentPreviews")
	case result.Cursor.HasMore == nil:
		return nil, errors.New("incidents: query: missing cursor.hasMore")
	case *result.Cursor.HasMore && strings.TrimSpace(result.Cursor.NextValue) == "":
		return nil, errors.New("incidents: query: empty cursor.nextValue with hasMore=true")
	case *result.Cursor.HasMore && len(result.IncidentPreviews) == 0:
		return nil, errors.New("incidents: query: empty incidentPreviews with hasMore=true")
	}

	return &result, nil
}

// doRequest builds and executes a POST request against the IRM API.
// The IRM API uses POST for all operations (gRPC-style).
func (c *IncidentClient) doRequest(ctx context.Context, path string, body io.Reader) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.host+path, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	if path == incCreatePath {
		// A create may already have succeeded. Neither the retry transport nor
		// a 307/308 redirect should replay its body.
		req.GetBody = nil
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}

	return resp, nil
}
