package cloud

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
)

const (
	accessPoliciesPath = "/api/v1/accesspolicies"
	// maxPageSize is the largest page the list endpoints serve.
	maxPageSize = 500
)

// AccessPolicy is a Grafana Cloud access policy.
type AccessPolicy struct {
	ID          string                  `json:"id,omitempty"`
	OrgID       string                  `json:"orgId,omitempty"`
	Name        string                  `json:"name"`
	DisplayName string                  `json:"displayName,omitempty"`
	Scopes      []string                `json:"scopes"`
	Realms      []AccessPolicyRealm     `json:"realms"`
	Conditions  *AccessPolicyConditions `json:"conditions,omitempty"`
	Status      string                  `json:"status,omitempty"`
	CreatedAt   string                  `json:"createdAt,omitempty"`
	UpdatedAt   string                  `json:"updatedAt,omitempty"`
}

// AccessPolicyRealm binds a policy to an org or a stack.
type AccessPolicyRealm struct {
	Type          string        `json:"type"`
	Identifier    string        `json:"identifier"`
	LabelPolicies []LabelPolicy `json:"labelPolicies,omitempty"`
}

// LabelPolicy restricts metrics or logs reads to series matching Selector.
type LabelPolicy struct {
	Selector string `json:"selector"`
}

// AccessPolicyConditions restricts where a policy's tokens may be used from.
type AccessPolicyConditions struct {
	AllowedSubnets []string `json:"allowedSubnets,omitempty"`
}

// UpdateAccessPolicyRequest replaces a policy's mutable fields. The name
// cannot be changed.
type UpdateAccessPolicyRequest struct {
	DisplayName string                  `json:"displayName,omitempty"`
	Scopes      []string                `json:"scopes"`
	Realms      []AccessPolicyRealm     `json:"realms"`
	Conditions  *AccessPolicyConditions `json:"conditions,omitempty"`
	Status      string                  `json:"status,omitempty"`
}

// AccessPolicyLocation addresses access policy requests: the region the
// policies live in and the numeric org ID. A user OAuth login must send the org
// ID; an access policy token belongs to one org, so OrgID stays zero for one.
type AccessPolicyLocation struct {
	Region string
	OrgID  int
}

// AccessPolicyFilter narrows an access policy list. Empty fields are omitted.
type AccessPolicyFilter struct {
	Name            string
	RealmType       string
	RealmIdentifier string
	Status          string
}

// ListAccessPolicies returns the policies at loc matching filter. It
// follows pages until it holds more than limit policies or the last page is
// read; limit <= 0 reads every page. hasMore reports that unread pages remain.
func (c *GCOMClient) ListAccessPolicies(ctx context.Context, loc AccessPolicyLocation, filter AccessPolicyFilter, limit int) ([]AccessPolicy, bool, error) {
	query := url.Values{}
	setIfNotEmpty(query, "name", filter.Name)
	setIfNotEmpty(query, "realmType", filter.RealmType)
	setIfNotEmpty(query, "realmIdentifier", filter.RealmIdentifier)
	setIfNotEmpty(query, "status", filter.Status)
	return listPages[AccessPolicy](ctx, c, accessPoliciesPath, loc, query, limit)
}

// GetAccessPolicy returns one policy by ID.
func (c *GCOMClient) GetAccessPolicy(ctx context.Context, loc AccessPolicyLocation, id string) (AccessPolicy, error) {
	var policy AccessPolicy
	err := c.doRegional(ctx, http.MethodGet, accessPoliciesPath+"/"+url.PathEscape(id), loc, nil, nil, &policy)
	return policy, err
}

// CreateAccessPolicy creates a policy. Server-assigned fields in policy are
// not sent.
func (c *GCOMClient) CreateAccessPolicy(ctx context.Context, loc AccessPolicyLocation, policy AccessPolicy) (AccessPolicy, error) {
	body := struct {
		Name        string                  `json:"name"`
		DisplayName string                  `json:"displayName,omitempty"`
		Scopes      []string                `json:"scopes"`
		Realms      []AccessPolicyRealm     `json:"realms"`
		Conditions  *AccessPolicyConditions `json:"conditions,omitempty"`
	}{policy.Name, policy.DisplayName, policy.Scopes, policy.Realms, policy.Conditions}
	var created AccessPolicy
	err := c.doRegional(ctx, http.MethodPost, accessPoliciesPath, loc, nil, body, &created)
	return created, err
}

// UpdateAccessPolicy replaces a policy's mutable fields.
func (c *GCOMClient) UpdateAccessPolicy(ctx context.Context, loc AccessPolicyLocation, id string, r UpdateAccessPolicyRequest) (AccessPolicy, error) {
	var updated AccessPolicy
	err := c.doRegional(ctx, http.MethodPost, accessPoliciesPath+"/"+url.PathEscape(id), loc, nil, r, &updated)
	return updated, err
}

// DeleteAccessPolicy deletes a policy and every token issued for it.
func (c *GCOMClient) DeleteAccessPolicy(ctx context.Context, loc AccessPolicyLocation, id string) error {
	return c.doRegional(ctx, http.MethodDelete, accessPoliciesPath+"/"+url.PathEscape(id), loc, nil, nil, nil)
}

func listPages[T any](ctx context.Context, c *GCOMClient, path string, loc AccessPolicyLocation, query url.Values, limit int) ([]T, bool, error) {
	items := []T{}
	query.Set("pageSize", strconv.Itoa(maxPageSize))
	for {
		var page struct {
			Items    []T `json:"items"`
			Metadata struct {
				Pagination struct {
					NextPage *string `json:"nextPage"`
				} `json:"pagination"`
			} `json:"metadata"`
		}
		if err := c.doRegional(ctx, http.MethodGet, path, loc, query, nil, &page); err != nil {
			return nil, false, err
		}
		items = append(items, page.Items...)
		next := page.Metadata.Pagination.NextPage
		if next == nil || *next == "" {
			return items, false, nil
		}
		if limit > 0 && len(items) > limit {
			return items, true, nil
		}
		// nextPage is a relative URL; take only its cursor so every request
		// stays on the configured host and path.
		nextURL, err := url.Parse(*next)
		if err != nil {
			return nil, false, fmt.Errorf("gcom client: parse next page %q: %w", *next, err)
		}
		cursor := nextURL.Query().Get("pageCursor")
		if cursor == "" {
			return nil, false, fmt.Errorf("gcom client: next page %q has no pageCursor", *next)
		}
		query.Set("pageCursor", cursor)
	}
}

// doRegional sends a request to a regional endpoint, which every access policy
// and token route requires. A nil out discards the response body.
func (c *GCOMClient) doRegional(ctx context.Context, method, path string, loc AccessPolicyLocation, query url.Values, body, out any) error {
	endpoint, err := c.buildURL(path)
	if err != nil {
		return err
	}
	q := url.Values{}
	maps.Copy(q, query)
	q.Set("region", loc.Region)
	if loc.OrgID != 0 {
		q.Set("orgId", strconv.Itoa(loc.OrgID))
	}
	endpoint += "?" + q.Encode()

	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("gcom client: marshal request: %w", err)
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return fmt.Errorf("gcom client: create request: %w", err)
	}
	c.setHeaders(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gcom client: do request: %w", err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("gcom client: read response body: %w", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		return newGCOMHTTPError(resp, respBody)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(respBody, out); err != nil {
		return fmt.Errorf("gcom client: decode response: %w", err)
	}
	return nil
}

func setIfNotEmpty(q url.Values, key, value string) {
	if value != "" {
		q.Set(key, value)
	}
}
