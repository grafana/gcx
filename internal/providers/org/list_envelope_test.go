package org //nolint:testpackage // Tests exercise private command constructors.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/testutils"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rolesBody    = `[{"uid":"writer-uid","name":"fixed:org.users:writer"},{"uid":"reader-uid","name":"fixed:org.users:reader"},{"uid":"custom-uid","name":"custom:role"}]`
	accountsBody = `{"totalCount":2,"serviceAccounts":[{"id":1,"name":"one","role":"Viewer"},{"id":2,"name":"two","role":"Editor"}]}`
)

// runOrgList runs a list command against a server that answers every request
// with body, and returns stdout and stderr.
func runOrgList(t *testing.T, build func(*testLoader) *cobra.Command, body string, args ...string) (string, string) {
	t.Helper()
	testutils.SetAgentMode(t, false)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	cmd := build(&testLoader{host: server.URL})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	require.NoError(t, cmd.Execute())
	return stdout.String(), stderr.String()
}

func newRolesList(l *testLoader) *cobra.Command    { return newRolesListCommand(l) }
func newAccountsList(l *testLoader) *cobra.Command { return newAccountsListCommand(l) }

func TestRolesListEnvelopeCountsTheFilteredSet(t *testing.T) {
	testutils.PinArgv(t, "gcx", "org", "roles", "list", "--filter", "fixed:", "--limit", "1")
	stdout, stderr := runOrgList(t, newRolesList, rolesBody, "--filter", "fixed:", "--limit", "1", "-o", "json")

	var got testListEnvelope[Role]
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	require.Len(t, got.Items, 1)
	assert.Equal(t, "writer-uid", got.Items[0].UID)
	assert.True(t, got.Metadata.Truncated)
	assert.Equal(t, 1, got.Metadata.Counts.Returned)
	require.NotNil(t, got.Metadata.Counts.Total)
	assert.Equal(t, 2, *got.Metadata.Counts.Total, "total is the roles that match --filter, not every role")
	assert.Equal(t, map[string]any{"--filter": "fixed:"}, got.Metadata.Filters.Applied)
	assert.Equal(t, []string{"--filter"}, got.Metadata.Filters.Available)
	require.NotNil(t, got.Metadata.Next)
	assert.Equal(t, "gcx org roles list --filter fixed: --limit 0", *got.Metadata.Next)
	assert.Contains(t, stderr, "showing first 1 of 2")
	assert.Contains(t, stderr, "--filter")
}

func TestRolesListEnvelopeWithoutFilterAppliesNothing(t *testing.T) {
	stdout, stderr := runOrgList(t, newRolesList, rolesBody, "-o", "json")
	var got testListEnvelope[Role]
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Len(t, got.Items, 3)
	assert.False(t, got.Metadata.Truncated)
	assert.Empty(t, got.Metadata.Filters.Applied)
	assert.Empty(t, stderr)
}

func TestRolesListEmptyFilterMatchIsAnEmptyArray(t *testing.T) {
	stdout, _ := runOrgList(t, newRolesList, rolesBody, "--filter", "nothing", "-o", "json")
	assert.Contains(t, stdout, `"items": []`)
	var got testListEnvelope[Role]
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Empty(t, got.Items)
	assert.Equal(t, 0, got.Metadata.Counts.Returned)
	require.NotNil(t, got.Metadata.Counts.Total)
	assert.Equal(t, 0, *got.Metadata.Counts.Total)
	assert.Equal(t, map[string]any{"--filter": "nothing"}, got.Metadata.Filters.Applied)
}

func TestServiceAccountsListEnvelope(t *testing.T) {
	testutils.PinArgv(t, "gcx", "org", "service-accounts", "list", "--limit", "1")
	stdout, stderr := runOrgList(t, newAccountsList, accountsBody, "--limit", "1", "-o", "json")
	var got testListEnvelope[ServiceAccount]
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Equal(t, "gcx.list", got.Type)
	assert.Equal(t, "1", got.SchemaVersion)
	require.Len(t, got.Items, 1)
	assert.Equal(t, "one", got.Items[0].Name)
	assert.True(t, got.Metadata.Truncated)
	require.NotNil(t, got.Metadata.Counts.Total)
	assert.Equal(t, 2, *got.Metadata.Counts.Total)
	assert.Empty(t, got.Metadata.Filters.Available)
	require.NotNil(t, got.Metadata.Next)
	assert.Equal(t, "gcx org service-accounts list --limit 0", *got.Metadata.Next)
	assert.Contains(t, stderr, "showing first 1 of 2")
}

func TestServiceAccountsListEmptyEnvelope(t *testing.T) {
	stdout, _ := runOrgList(t, newAccountsList, `{"totalCount":0,"serviceAccounts":[]}`, "-o", "json")
	assert.Contains(t, stdout, `"items": []`)
	var got testListEnvelope[ServiceAccount]
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.False(t, got.Metadata.Truncated)
	assert.Nil(t, got.Metadata.Next)
}

// TestOrgListYAMLKeyOrder pins the envelope's top-level key order, which the
// default YAML codec would sort alphabetically.
func TestOrgListYAMLKeyOrder(t *testing.T) {
	for name, tc := range map[string]struct {
		make func(*testLoader) *cobra.Command
		body string
	}{
		"users":            {func(l *testLoader) *cobra.Command { return newListCommand(l) }, `[{"userId":1,"login":"alice"}]`},
		"service accounts": {newAccountsList, accountsBody},
		"roles":            {newRolesList, rolesBody},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _ := runOrgList(t, tc.make, tc.body, "-o", "yaml")
			last := -1
			for _, key := range []string{"\ntype: ", "\nschema_version: ", "\nmetadata:", "\nitems:"} {
				idx := strings.Index("\n"+stdout, key)
				require.Greater(t, idx, last, "key %q out of order in:\n%s", key, stdout)
				last = idx
			}
		})
	}
}

// TestOrgListTablesHaveNoEnvelope keeps the human formats on the display value.
func TestOrgListTablesHaveNoEnvelope(t *testing.T) {
	for name, tc := range map[string]struct {
		make func(*testLoader) *cobra.Command
		body string
		want string
	}{
		"users":            {func(l *testLoader) *cobra.Command { return newListCommand(l) }, `[{"userId":1,"login":"alice"}]`, "LOGIN"},
		"service accounts": {newAccountsList, accountsBody, "TOKENS"},
		"roles":            {newRolesList, rolesBody, "DESCRIPTION"},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _ := runOrgList(t, tc.make, tc.body, "-o", "table")
			assert.Contains(t, stdout, tc.want)
			assert.NotContains(t, stdout, "gcx.list")
			assert.NotContains(t, stdout, "metadata")
		})
	}
}
