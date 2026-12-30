package alert

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers"
)

const (
	qualityAPIPrefix = "/apis/alertrulequality.alerting.grafana.app/v0alpha1"
	qualityRoutePath = "non-compliant-rules"

	// qualityMaxLimit is the endpoint's page size cap.
	qualityMaxLimit = 500
	// qualityDefaultLimit is the CLI's default page size.
	qualityDefaultLimit = 50

	paramLimit        = "limit"
	paramOffset       = "offset"
	paramFolder       = "folder"
	paramTeam         = "team"
	paramGroup        = "group"
	paramRuleName     = "ruleName"
	paramLabel        = "label"
	paramMissingField = "missingField"
	paramEnforcement  = "enforcement"
)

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
		paramFolder:       q.Folder,
		paramTeam:         q.Team,
		paramGroup:        q.Group,
		paramRuleName:     q.RuleName,
		paramMissingField: q.Missing,
		paramEnforcement:  q.Enforcement,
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
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		return nil, fmt.Errorf("failed to decode response: %w", err)
	}
	// The matched count predates team filtering and pagination.
	if matched := keys["matched"]; len(matched) == 0 || string(matched) == "null" {
		return nil, qualityCompatibilityError("The alert quality response lacks a matched count.")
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
	if q.Limit > 0 && len(list.Rules) > q.Limit {
		return nil, qualityCompatibilityError(fmt.Sprintf("The alert quality endpoint returned %d rules for limit %d.", len(list.Rules), q.Limit))
	}
	return &list, nil
}

func qualityCompatibilityError(details string) error {
	return &gcxerrors.DetailedError{
		Summary:     gcxerrors.SummaryEndpointNotAvailable,
		Details:     details,
		Suggestions: []string{"Use a Grafana instance that supports alert quality filters and pagination"},
	}
}

func qualityStatusError(resp *http.Response) error {
	err := fmt.Errorf("list non-compliant rules: %w", providers.HandleErrorResponse(resp))
	if resp.StatusCode != http.StatusNotFound {
		return err
	}
	return &gcxerrors.DetailedError{
		Summary: gcxerrors.SummaryEndpointNotAvailable,
		Details: err.Error(),
		Parent:  err,
		Suggestions: []string{
			"Use a Grafana Enterprise or Grafana Cloud instance that supports alert quality filters and pagination",
			"Check that the alerting.ruleQuality feature toggle is enabled on the instance",
		},
	}
}

// ListAllNonCompliantRules pages through the endpoint in pages of the cap size
// and returns every matching rule. Score and counts come from the first page.
// q.Limit and q.Offset are ignored.
func (c *Client) ListAllNonCompliantRules(ctx context.Context, q QualityQuery) (*QualityList, error) {
	q.Limit = qualityMaxLimit
	q.Offset = 0

	var all *QualityList
	seen := map[string]struct{}{}
	for {
		page, err := c.ListNonCompliantRules(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, rule := range page.Rules {
			if _, duplicate := seen[rule.RuleUID]; duplicate {
				return nil, fmt.Errorf("list non-compliant rules: duplicate rule UID %q while paging, retry --all when the rules are stable or use --limit to fetch a single page", rule.RuleUID)
			}
			seen[rule.RuleUID] = struct{}{}
		}
		if all == nil {
			all = page
		} else {
			all.Rules = append(all.Rules, page.Rules...)
		}
		if len(page.Rules) < q.Limit {
			return all, nil
		}
		q.Offset += len(page.Rules)
	}
}
