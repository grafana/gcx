package alert_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const importTestRules = `[{alert: Down, expr: up}]`

func TestRuleImportsUpsert_FileDocuments(t *testing.T) {
	setAgentMode(t, false)
	group := `[{name: g, rules: ` + importTestRules + `}]`
	tests := []struct {
		name, input, namespace string
		want                   []map[string][]string
	}{
		{name: "YAML scalar keys", input: "yes: " + group + "\ntrue: " + group, want: []map[string][]string{{"true": {"g"}}, {"yes": {"g"}}}},
		{name: "envelope marker keys", input: "kind: " + group + "\napiVersion: " + group, want: []map[string][]string{{"apiVersion": {"g"}}, {"kind": {"g"}}}},
		{name: "implicit documents in order, including empty documents", namespace: "ns",
			input: "groups: [{name: first, rules: " + importTestRules + "}]\n---\n# empty\n---\nname: second\nrules: " + importTestRules + "\n---\n",
			want:  []map[string][]string{{"ns": {"first", "second"}}}},
		{name: "filter scans every namespace map", namespace: "selected",
			input: "other: " + group + "\nselected: [{name: first, rules: " + importTestRules + "}]\n---\nselected: [{name: second, rules: " + importTestRules + "}]",
			want:  []map[string][]string{{"selected": {"first", "second"}}}},
		{name: "alias and merge override", input: `ns:
  - &base {name: first, rules: ` + importTestRules + `}
  - {<<: *base, name: second}
other: [*base]`, want: []map[string][]string{{"ns": {"first", "second"}}, {"other": {"first"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var posts []map[string][]string
			loader := newAlertFixture(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, "/api/convert/prometheus/config/v1/rules", r.URL.Path)
				var body map[string][]alert.RulerRuleGroup
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				names := make(map[string][]string, len(body))
				for namespace, groups := range body {
					for _, group := range groups {
						names[namespace] = append(names[namespace], group.Name)
						assert.Equal(t, []alert.RulerRule{{Alert: "Down", Expr: "up"}}, group.Rules)
					}
				}
				posts = append(posts, names)
				w.WriteHeader(http.StatusAccepted)
			})
			args := []string{"rule-imports", "upsert", "-f", "-"}
			if tt.namespace != "" {
				args = append(args, tt.namespace)
			}
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, tt.input)
			require.NoError(t, err)
			assert.Equal(t, tt.want, posts)
		})
	}
}

func TestRuleImportsUpsert_RejectsInvalidFileDocuments(t *testing.T) {
	setAgentMode(t, false)
	tests := []struct {
		name, input string
		want        []string
	}{
		{"envelope is not unwrapped", "apiVersion: example/v1\nkind: RuleGroup\nspec:\n  name: api\n  rules: " + importTestRules, []string{"document 1", "must contain a list of rule groups", `"apiVersion"`}},
		{"duplicate namespace", "ns: []\n'ns': []", []string{"document 1", `duplicate key "ns"`, "at $"}},
		{"duplicate group field", "groups: [{name: g, rules: [], name: h}]", []string{"document 1", `duplicate key "name"`, `$["groups"][0]`}},
		{"duplicate rule field in second YAML document", "---\n# skipped\n---\nns: [{name: g, rules: [{alert: Down, expr: up, expr: down}]}]", []string{"document 2", `duplicate key "expr"`, `$["ns"][0]["rules"][0]`}},
		{"duplicate nested JSON key", `{"ns":[{"name":"g","rules":[{"alert":"Down","expr":"up","labels":{"yes":"one","ye\u0073":"two"}}]}]}`, []string{"document 1", `duplicate object member name "yes"`, "/ns/0/rules/0/labels"}},
		{"unknown group field in wrapper", "groups: [{name: g, rules: [], extra: true}]", []string{"document 1", `unexpected field "extra"`, `$["groups"][0]`}},
		{"unknown group field in map", "ns: [{name: g, rules: [], extra: true}]", []string{"document 1", `unexpected field "extra"`, `$["ns"][0]`}},
		{"unknown rule field", "name: g\nrules: [{alert: Down, expr: up, extra: true}]", []string{"document 1", `unexpected field "extra"`, `$["rules"][0]`}},
		{"mixed document shapes", "name: one\nrules: " + importTestRules + "\n---\nns: [{name: two, rules: " + importTestRules + "}]", []string{"document 1", "document 2", "different rule import shapes"}},
		{"duplicate group across documents", "ns: [{name: repeated, rules: " + importTestRules + "}]\n---\n# empty\n---\nns: [{name: repeated, rules: " + importTestRules + "}]", []string{"document 1", "document 3", `namespace "ns" has rule group "repeated"`}},
		{"duplicate explicit key alongside merge", "ns: [{name: one, rules: &rules " + importTestRules + "}, {<<: {rules: *rules}, name: two, name: three}]", []string{"document 1", `duplicate key "name"`, `$["ns"][1]`}},
		{"all empty", "---\n# no rules\n---\n\n", []string{"no non-empty documents"}},
		{"explicit null", "---\nnull\n", []string{"document 1", "must be an object"}},
		{"padded duration in second document", "name: one\nrules: " + importTestRules + "\n---\nname: two\nquery_offset: ' 30s '\nrules: " + importTestRules, []string{"document 2", `invalid query_offset " 30s "`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
				[]string{"rule-imports", "upsert", "ns", "-f", "-", "--contact-point=cp"}, tt.input)
			require.Error(t, err)
			for _, want := range tt.want {
				require.ErrorContains(t, err, want)
			}
			assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
			assert.Empty(t, stdout)
		})
	}
}

func TestRuleImportsUpsert_PreservesLiteralFilenameAndDurations(t *testing.T) {
	setAgentMode(t, false)
	t.Chdir(t.TempDir())
	input := `name: api
interval: 60s
query_offset: 0s
rules:
  - alert: Down
    expr: up
    for: 60s
    keep_firing_for: 60s
`
	require.NoError(t, os.WriteFile(" - ", []byte(input), 0o600))
	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader),
		[]string{"rule-imports", "upsert", "ns", "-f", " - "}, "bad stdin")
	require.NoError(t, err)
	assert.JSONEq(t, `{"ns":[{"name":"api","interval":"60s","query_offset":"0s","rules":[{"alert":"Down","expr":"up","for":"60s","keep_firing_for":"60s"}]}]}`, string(got.body))

	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
		[]string{"rule-imports", "upsert", "ns", "-f", ""}, strings.TrimSpace(input))
	require.ErrorContains(t, err, "must not be empty")
	assert.Equal(t, gcxerrors.ExitUsageError, exitCodeOf(err))
}
