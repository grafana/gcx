//nolint:testpackage // white-box test drives the private OnCall command builder
package irm

import (
	"bytes"
	"context"
	"testing"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fieldSelectOnCallAPI struct {
	OnCallAPI

	users []User
}

func (f *fieldSelectOnCallAPI) ListUsers(context.Context) ([]User, error) {
	return f.users, nil
}

func TestUsersListFieldSelection(t *testing.T) {
	resetAgentMode(t)

	client := &fieldSelectOnCallAPI{users: []User{{
		PK:       "U123",
		Username: "ward",
		Email:    "ward@example.com",
	}}}

	for _, tc := range []struct {
		fields      string
		wantWarning string
		wantJSON    string
	}{
		{"username,email", "spec.username for username; spec.email for email", `[{"email":null,"username":null}]`},
		{"spec.username,spec.email", "", `[{"spec.email":"ward@example.com","spec.username":"ward"}]`},
		{"pk", "metadata.name", `[{"pk":null}]`},
		{"spec.pk", "metadata.name", `[{"spec.pk":null}]`},
		{"metadata.name", "", `[{"metadata.name":"U123"}]`},
		{"metadata.uid", "unknown field(s) in --json: metadata.uid", `[{"metadata.uid":null}]`},
		{"uid", "unknown field(s) in --json: uid", `[{"uid":null}]`},
	} {
		t.Run(tc.fields, func(t *testing.T) {
			cmd := newUsersCommand(&fakeLoader{client: client})
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs([]string{"list", "--json", tc.fields})

			err := cmd.ExecuteContext(context.Background())
			require.NoError(t, err)
			assert.JSONEq(t, tc.wantJSON, stdout.String())
			if tc.wantWarning != "" {
				assert.Contains(t, stderr.String(), tc.wantWarning)
				assert.NotContains(t, stderr.String(), "Did you mean metadata.uid")
				return
			}
			assert.Empty(t, stderr.String())
		})
	}
}

func TestUsersListRejectsPositionalArgs(t *testing.T) {
	resetAgentMode(t)

	cmd := newUsersCommand(&fakeLoader{client: &fieldSelectOnCallAPI{}})
	cmd.SetArgs([]string{"list", "unexpected"})

	require.Error(t, cmd.ExecuteContext(context.Background()))
}

func TestIntegrationListFieldSuggestions(t *testing.T) {
	codec := cmdio.NewFieldSelectCodecWithValidator([]string{"labels"}, makeListFieldValidator[Integration]("id"))
	objs, err := itemsToUnstructured([]Integration{{ID: "I123"}}, "Integration", "id", "default")
	require.NoError(t, err)
	var stdout, stderr bytes.Buffer
	codec.SetWarningWriter(&stderr)
	require.NoError(t, codec.Encode(&stdout, objs))
	assert.Contains(t, stderr.String(), "Did you mean spec.labels?")
	assert.NotContains(t, stderr.String(), "metadata.labels")
	assert.JSONEq(t, `[{"labels":null}]`, stdout.String())
}

func TestResolutionNoteListFieldSelection(t *testing.T) {
	resetAgentMode(t)
	for _, tc := range []struct{ field, warning, output string }{
		{"text", "Did you mean spec.text?", `[{"text":null}]`},
		{"id", "Did you mean metadata.name?", `[{"id":null}]`},
		{"metadata.name,spec.text", "", `[{"metadata.name":"M1","spec.text":"done"}]`},
	} {
		t.Run(tc.field, func(t *testing.T) {
			cmd := newResolutionNotesCmd(&fakeLoader{client: &fakeResolutionNotesAPI{}})
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs([]string{"list", "--json", tc.field})
			require.NoError(t, cmd.ExecuteContext(context.Background()))
			assert.JSONEq(t, tc.output, stdout.String())
			if tc.warning == "" {
				assert.Empty(t, stderr.String())
			} else {
				assert.Contains(t, stderr.String(), tc.warning)
			}
		})
	}
}
