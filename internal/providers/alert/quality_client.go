package alert

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
)

// Route and query parameter names of the non-compliant rules endpoint. The
// endpoint spec fixes the group, limit and offset, and the paging defaults.
// Every other name below is a GUESS to verify once the endpoint is deployed.
const (
	qualityAPIPrefix = "/apis/alertrulequality.alerting.grafana.app/v0alpha1"
	// GUESS: route path segment under the namespace.
	qualityRoutePath = "non-compliant-rules"

	// qualityMaxLimit is the endpoint's page size cap.
	qualityMaxLimit = 500
	// qualityDefaultLimit is the endpoint's page size when no limit is sent.
	qualityDefaultLimit = 50

	paramLimit  = "limit"
	paramOffset = "offset"
	// GUESS: the names below are not fixed by the spec.
	paramFolder      = "folder"
	paramTeam        = "team"
	paramGroup       = "group"
	paramRuleName    = "ruleName"
	paramSearch      = "search"
	paramLabel       = "label"
	paramMissing     = "missing"
	paramEnforcement = "enforcement"
)

// Enforcement filter values. GUESS: the value spellings are not fixed by the spec.
const (
	QualityEnforced   = "enforced"
	QualityDetectOnly = "detect-only"
)

// QualityQuery holds the filters and paging of one non-compliant rules request.
// Empty fields are omitted from the query string.
type QualityQuery struct {
	Folder      string
	Team        string
	Group       string
	RuleName    string
	Search      string
	Labels      []string
	Missing     string
	Enforcement string
	Limit       int
	Offset      int
}

// values maps the query onto the endpoint's query parameters.
func (q QualityQuery) values() url.Values {
	v := url.Values{}
	for param, val := range map[string]string{
		paramFolder:      q.Folder,
		paramTeam:        q.Team,
		paramGroup:       q.Group,
		paramRuleName:    q.RuleName,
		paramSearch:      q.Search,
		paramMissing:     q.Missing,
		paramEnforcement: q.Enforcement,
	} {
		if val != "" {
			v.Set(param, val)
		}
	}
	for _, l := range q.Labels {
		v.Add(paramLabel, l)
	}
	if q.Limit > 0 {
		v.Set(paramLimit, strconv.Itoa(q.Limit))
	}
	if q.Offset > 0 {
		v.Set(paramOffset, strconv.Itoa(q.Offset))
	}
	return v
}

// ListNonCompliantRules returns one page of non-compliant rules.
func (c *Client) ListNonCompliantRules(ctx context.Context, q QualityQuery) (*QualityList, error) {
	path := fmt.Sprintf("%s/namespaces/%s/%s", qualityAPIPrefix, url.PathEscape(c.namespace), qualityRoutePath)
	if params := q.values(); len(params) > 0 {
		path += "?" + params.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.host+path, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to execute request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, qualityStatusError(resp)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response: %w", err)
	}
	// The field names are unconfirmed, so a missing one must fail instead of decoding to zero values.
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	for _, k := range []string{"rules", "nonCompliant", "total"} {
		if _, ok := keys[k]; !ok {
			return nil, fmt.Errorf("list non-compliant rules: response lacks the %q field, the endpoint may differ from what this command expects", k)
		}
	}
	var list QualityList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	return &list, nil
}

// qualityStatusError wraps a non-2xx response with the operation. A 404 gets
// a hint, since it usually means the feature or the experimental APIs are off.
func qualityStatusError(resp *http.Response) error {
	err := fmt.Errorf("list non-compliant rules: %w", providers.HandleErrorResponse(resp))
	if resp.StatusCode != http.StatusNotFound {
		return err
	}
	return &gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryEndpointNotAvailable,
		Details:     err.Error(),
		Parent:      err,
		Suggestions: []string{"Check that the alerting.ruleQuality feature toggle and the experimental APIs flag are enabled on this Grafana instance"},
	}
}

// ListAllNonCompliantRules pages through the endpoint in pages of the cap size
// and returns every matching rule. Score and counts come from the first page.
// q.Limit and q.Offset are ignored.
func (c *Client) ListAllNonCompliantRules(ctx context.Context, q QualityQuery) (*QualityList, error) {
	q.Limit = qualityMaxLimit
	q.Offset = 0

	var all *QualityList
	var prevFirst string
	for {
		page, err := c.ListNonCompliantRules(ctx, q)
		if err != nil {
			return nil, err
		}
		if all == nil {
			all = page
		} else {
			// A page that repeats the previous one means the endpoint ignores the offset.
			if len(page.Rules) > 0 && page.Rules[0].RuleUID == prevFirst {
				return nil, errors.New("list non-compliant rules: the endpoint is not advancing through pages, use --limit to fetch a single page")
			}
			all.Rules = append(all.Rules, page.Rules...)
		}
		// Only a short page ends the loop.
		if len(page.Rules) < q.Limit {
			return all, nil
		}
		prevFirst = page.Rules[0].RuleUID
		q.Offset += len(page.Rules)
	}
}
