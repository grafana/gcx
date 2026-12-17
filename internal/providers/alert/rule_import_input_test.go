package alert_test

import (
	"encoding/json"
	"fmt"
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
		{name: "literal merge key", input: `<<: {ns: ` + group + `}
"<<": ` + group, want: []map[string][]string{{"<<": {"g"}}, {"ns": {"g"}}}},
		{name: "anchor redefined", input: "ns: [{name: first, rules: &rules " + importTestRules + "}]\n---\n" +
			"ns: [{name: second, rules: &rules " + importTestRules + "}, {name: third, rules: *rules}]",
			want: []map[string][]string{{"ns": {"first", "second", "third"}}}},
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
			_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(loader, 1024), args, tt.input)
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
		{"duplicate group in namespace", "ns: [{name: g, rules: " + importTestRules + "}, {name: g, rules: " + importTestRules + "}]", []string{"document 1", `namespace "ns"`, `duplicate rule group "g"`}},
		{"duplicate group in wrapper", "groups: [{name: g, rules: " + importTestRules + "}, {name: g, rules: " + importTestRules + "}]", []string{"document 1", `namespace "ns"`, `duplicate rule group "g"`}},
		{"cross-document alias", "ns: [{name: first, rules: &rules " + importTestRules + "}]\n---\nns: [{name: second, rules: *rules}]", []string{"document 2", `alias "rules" refers to an anchor outside this document`}},
		{"empty wrapper", "groups: []", []string{"document 1", "has no rule groups"}},
		{"empty map", "{}", []string{"document 1", "has no rule groups"}},
		{"empty wrapper after valid group", "name: g\nrules: " + importTestRules + "\n---\ngroups: []", []string{"document 2", "has no rule groups"}},
		{"empty map after valid namespace", "ns: [{name: g, rules: " + importTestRules + "}]\n---\n{}", []string{"document 2", "has no rule groups"}},
		{"all empty", "---\n# no rules\n---\n\n", []string{"no non-empty documents"}},
		{"explicit null", "---\nnull\n", []string{"document 1", "must be an object"}},
		{"padded duration in second document", "name: one\nrules: " + importTestRules + "\n---\nname: two\nquery_offset: ' 30s '\nrules: " + importTestRules, []string{"document 2", `invalid query_offset " 30s "`}},
		{"invalid duration in excluded namespace", "ns: [{name: g, rules: " + importTestRules + "}]\nother: [{name: g, interval: 0.0, rules: " + importTestRules + "}]", []string{"document 1", `namespace "other"`, `invalid interval "0.0"`}},
		{"duplicate group in excluded namespace", "ns: [{name: g, rules: " + importTestRules + "}]\nother: [{name: g, rules: " + importTestRules + "}, {name: g, rules: " + importTestRules + "}]", []string{"document 1", `namespace "other"`, `duplicate rule group "g"`}},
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

func TestRuleImportsUpsert_FileBudget(t *testing.T) {
	setAgentMode(t, false)
	const limit = 1024
	scalar := strings.Repeat("x", 365)
	group := func(name string, aliases int) string {
		return fmt.Sprintf("name: %s\nrules: [{alert: Down, expr: &expr %s}%s]\n", name, scalar,
			strings.Repeat(", {alert: Other, expr: *expr}", aliases))
	}
	for _, tt := range []struct{ name, input, want string }{
		{"alias fan-out", group("g", 4), "document 1: expanded rule import input exceeds the 1024-byte limit"},
		{"expansion across documents", group("one", 1) + "---\n" + group("two", 1), "document 2: expanded rule import input exceeds the 1024-byte limit"},
		{"oversized input", group("g", 0) + "#" + strings.Repeat(" ", limit), "input exceeds the 1024-byte limit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(rejectAPICalls(t), limit),
				[]string{"rule-imports", "upsert", "ns", "-f", "-", "--datasource=ds", "--contact-point=cp"}, tt.input)
			require.ErrorContains(t, err, tt.want)
			assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
			assert.Empty(t, stdout)
		})
	}
}

func TestRuleImportsUpsert_TimestampKeyAlias(t *testing.T) {
	setAgentMode(t, false)
	const input = "labels: {&date 2001-12-14: x}\nname: *date\nrules: " + importTestRules + "\n"
	// The key and its alias each cost 13 bytes: the date, quotes, and a separator.
	const limit = 96
	require.Less(t, len(input), limit-1)
	args := []string{"rule-imports", "upsert", "ns", "-f", "-"}

	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(rejectAPICalls(t), limit-1), args, input)
	require.ErrorContains(t, err, "expanded rule import input exceeds the 95-byte limit")

	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(loader, limit), args, input)
	require.NoError(t, err)
	assert.JSONEq(t, `{"ns":[{"name":"2001-12-14","labels":{"2001-12-14":"x"},"rules":[{"alert":"Down","expr":"up"}]}]}`, string(got.body))
}

func TestRuleImportsUpsert_BareGroupTimestampKeyAliasDurations(t *testing.T) {
	setAgentMode(t, false)
	const prefix = "labels: {&date 2001-12-14: x}\nname: *date\ninterval: "
	const suffix = "\nrules: [{alert: Down, expr: up, for: 0}]\n"
	args := []string{"rule-imports", "upsert", "ns", "-f", "-"}

	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
		append(args, "--datasource=ds", "--contact-point=cp"), prefix+"0.0"+suffix)
	require.ErrorContains(t, err, `invalid interval "0.0" at $["interval"]`)

	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, prefix+"0"+suffix)
	require.NoError(t, err)
	assert.JSONEq(t, `{"ns":[{"name":"2001-12-14","interval":"0","labels":{"2001-12-14":"x"},"rules":[{"alert":"Down","expr":"up","for":"0"}]}]}`, string(got.body))
}

func TestRuleImportsUpsert_JSONFileBudget(t *testing.T) {
	setAgentMode(t, false)
	const limit = 128
	const prefix = `{"name":"g","rules":[{"alert":"Down","expr":"up","annotations":{"text":"<>&`
	const suffix = `"}}]}`
	input := prefix + strings.Repeat("&", limit-len(prefix)-len(suffix)) + suffix
	args := []string{"rule-imports", "upsert", "ns", "-f", "-"}

	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(rejectAPICalls(t), limit), args, input+"\n")
	require.ErrorContains(t, err, "input exceeds the 128-byte limit")

	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	_, _, err = runCmdSplit(t, alert.NewRuleImportsCommandsWithFileLimitForTest(loader, limit), args, input)
	require.NoError(t, err)
	want := strings.NewReplacer("<", `\u003c`, ">", `\u003e`, "&", `\u0026`).Replace(input)
	assert.Equal(t, `{"ns":[`+want+`]}`, string(got.body))
}

func TestRuleImportsUpsert_FileDurationPresence(t *testing.T) {
	setAgentMode(t, false)
	for _, tt := range []struct{ name, scalar, want, invalidField string }{
		{name: "absent"},
		{name: "null", scalar: "null"},
		{name: "plain zero", scalar: "0", want: "0"},
		{name: "quoted zero", scalar: `"0"`, want: "0"},
		{name: "empty interval", scalar: `""`, invalidField: "interval"},
		{name: "empty for", scalar: `""`, invalidField: "for"},
		{name: "object interval", scalar: `{}`, invalidField: "interval"},
		{name: "padded query offset", scalar: `" 1m "`, invalidField: "query_offset"},
		{name: "padded keep firing for", scalar: `" 1m "`, invalidField: "keep_firing_for"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			group := map[string]any{"name": "g"}
			rule := map[string]any{"alert": "Down", "expr": "up"}
			group["rules"] = []any{rule}
			if tt.name == "null" {
				group["labels"], group["limit"], rule["labels"], rule["annotations"] = nil, nil, nil, nil
			}
			for key, target := range map[string]map[string]any{"interval": group, "query_offset": group, "for": rule, "keep_firing_for": rule} {
				if tt.scalar != "" && (tt.invalidField == "" || tt.invalidField == key) {
					target[key] = json.RawMessage(tt.scalar)
				}
			}
			data, err := json.Marshal(group)
			require.NoError(t, err)
			for _, format := range []string{"json", "yaml"} {
				t.Run(format, func(t *testing.T) {
					input := string(data)
					if format == "yaml" {
						input = "---\n" + input
					}
					args := []string{"rule-imports", "upsert", "ns", "-f", "-"}
					if tt.invalidField != "" {
						stdout, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(rejectAPICalls(t)),
							append(args, "--datasource=ds", "--contact-point=cp"), input)
						path := "$"
						if tt.invalidField == "for" || tt.invalidField == "keep_firing_for" {
							path += `["rules"][0]`
						}
						require.ErrorContains(t, err, fmt.Sprintf("at %s[%q]", path, tt.invalidField))
						assert.Equal(t, gcxerrors.ExitGeneralError, exitCodeOf(err))
						assert.Empty(t, stdout)
						return
					}
					var got recordedRequest
					loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
					_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), args, input)
					require.NoError(t, err)
					want := `{"ns":[{"name":"g","rules":[{"alert":"Down","expr":"up"}]}]}`
					if tt.want == "0" {
						want = `{"ns":[{"name":"g","interval":"0","query_offset":"0","rules":[{"alert":"Down","expr":"up","for":"0","keep_firing_for":"0"}]}]}`
					}
					assert.JSONEq(t, want, string(got.body))
				})
			}
		})
	}
}

func TestRuleImportsUpsert_ResolvesDurationsAndMerges(t *testing.T) {
	setAgentMode(t, false)
	input := `groups:
  - &base
    name: first
    interval: &zero 0
    labels: {for: " 1m "}
    rules: [{<<: {alert: Down, expr: up, for: *zero}, keep_firing_for: *zero}]
  - {<<: *base, name: second, query_offset: *zero, interval: null}
`
	var got recordedRequest
	loader := newAlertFixture(t, recordRequests(t, &got, http.StatusAccepted, ""))
	_, _, err := runCmdSplit(t, alert.NewRuleImportsCommandsForTest(loader), []string{"rule-imports", "upsert", "ns", "-f", "-"}, input)
	require.NoError(t, err)
	assert.JSONEq(t, `{"ns":[
		{"name":"first","interval":"0","labels":{"for":" 1m "},"rules":[{"alert":"Down","expr":"up","for":"0","keep_firing_for":"0"}]},
		{"name":"second","query_offset":"0","labels":{"for":" 1m "},"rules":[{"alert":"Down","expr":"up","for":"0","keep_firing_for":"0"}]}
	]}`, string(got.body))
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
