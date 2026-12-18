package gcp

import (
	"context"
	"fmt"
	"sort"
)

// verifyAttempts bounds how long verification waits for a new key and its role
// grants to take effect. IAM changes are eventually consistent.
const verifyAttempts = 6

// KeyTokenSource turns a service account key file into an access token for the
// account. It is the seam that lets tests avoid the real token endpoint.
type KeyTokenSource interface {
	Token(ctx context.Context, credentials []byte) (string, error)
}

// ServiceReach says whether a service account can use one service in one
// project. Missing lists the IAM permissions it lacks.
type ServiceReach struct {
	Service string
	Project string
	Missing []string
}

// Usable reports whether the account holds every permission the service needs.
func (r ServiceReach) Usable() bool { return len(r.Missing) == 0 }

// servicePermissions are the permissions a datasource of the service needs in
// its default project: the Monitoring viewer role for Cloud Monitoring, and the
// BigQuery data viewer and job user roles for BigQuery.
func servicePermissions(service string) []string {
	if service == ServiceBigQuery {
		return []string{"bigquery.jobs.create", "bigquery.tables.getData"}
	}
	return []string{"monitoring.timeSeries.list"}
}

// WithToken returns a copy of the API that authenticates with token.
func (a *API) WithToken(token string) *API {
	c := *a
	c.Token = token
	return &c
}

// ServiceAccountToken exchanges the key for an access token, retrying while the
// new key becomes valid.
func (a *API) ServiceAccountToken(ctx context.Context, tokens KeyTokenSource, key Key) (string, error) {
	var token string
	var err error
	for i := range verifyAttempts {
		token, err = tokens.Token(ctx, key.Credentials)
		if err == nil {
			return token, nil
		}
		if i < verifyAttempts-1 {
			if serr := a.sleep(ctx); serr != nil {
				return "", serr
			}
		}
	}
	return "", fmt.Errorf("getting a token for the new key: %w", err)
}

// VerifyReach checks, as the service account that a is authenticated as, which
// of the service's permissions it holds in project. It retries while IAM
// changes propagate and returns the last result.
func (a *API) VerifyReach(ctx context.Context, project, service string) (ServiceReach, error) {
	need := servicePermissions(service)
	reach := ServiceReach{Service: service, Project: project, Missing: need}
	var lastErr error
	for i := range verifyAttempts {
		granted, err := a.TestPermissions(ctx, Scope{Kind: ScopeProject, ID: project}, need)
		lastErr = err
		if err == nil {
			reach.Missing = missingFrom(need, granted)
			if reach.Usable() {
				return reach, nil
			}
		}
		if i < verifyAttempts-1 {
			if serr := a.sleep(ctx); serr != nil {
				return reach, serr
			}
		}
	}
	return reach, lastErr
}

func missingFrom(need, granted []string) []string {
	have := make(map[string]bool, len(granted))
	for _, g := range granted {
		have[g] = true
	}
	var missing []string
	for _, n := range need {
		if !have[n] {
			missing = append(missing, n)
		}
	}
	sort.Strings(missing)
	return missing
}
