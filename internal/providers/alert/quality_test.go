package alert_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/alert"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

const qualityRoute = "/apis/alertrulequality.alerting.grafana.app/v0alpha1/namespaces/default/non-compliant-rules"

func newQualityFixture(t *testing.T, handler http.HandlerFunc) fakeGrafanaConfigLoader {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return fakeGrafanaConfigLoader{cfg: config.NamespacedRESTConfig{
		Config:    rest.Config{Host: srv.URL},
		Namespace: "default",
	}}
}

func sampleQualityList() alert.QualityList {
	score := 7.5
	return alert.QualityList{
		Rules: []alert.QualityRule{
			{
				RuleUID:     "rule-1",
				FolderUID:   "folder-1",
				FolderTitle: "Payments",
				Group:       "latency",
				Title:       "High latency",
				ManagerKind: "terraform",
				Findings: []alert.QualityFinding{
					{Kind: "annotation", Key: "runbook_url", Enforced: true},
					{Kind: "label", Key: "team"},
				},
			},
			{RuleUID: "rule-2", FolderUID: "folder-1", FolderTitle: "Payments", Group: "latency", Title: "Errors", Findings: []alert.QualityFinding{{Kind: "label", Key: "team"}}},
		},
		NonCompliant:    2,
		Matched:         2,
		Total:           8,
		ComplianceScore: &score,
	}
}

func TestQualityListJSON(t *testing.T) {
	setAgentMode(t, true)

	var gotPath string
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		writeJSON(w, sampleQualityList())
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.NoError(t, err)
	assert.Equal(t, qualityRoute, gotPath)

	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, 7.5, doc["complianceScore"], 0)
	assert.InDelta(t, 2, doc["nonCompliant"], 0)
	assert.InDelta(t, 8, doc["total"], 0)
	rules, ok := doc["rules"].([]any)
	require.True(t, ok)
	require.Len(t, rules, 2)
	first, ok := rules[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "rule-1", first["ruleUID"])
	assert.Equal(t, "terraform", first["managerKind"])
	findings, ok := first["findings"].([]any)
	require.True(t, ok)
	require.Len(t, findings, 2)
}

func TestQualityListFlagsMapToQuery(t *testing.T) {
	setAgentMode(t, true)

	var got url.Values
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		writeJSON(w, sampleQualityList())
	})

	_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{
		"list",
		"--folder", "f1",
		"--team", "t1",
		"--group", "g1",
		"--rule-name", "r1",
		"--label", "team=payments",
		"--label", "env=~prod.*",
		"--missing", "annotation:runbook_url",
		"--enforcement", "enforced",
		"--limit", "25",
	}, "")
	require.NoError(t, err)

	assert.Equal(t, "f1", got.Get("folder"))
	assert.Equal(t, "t1", got.Get("team"))
	assert.Equal(t, "g1", got.Get("group"))
	assert.Equal(t, "r1", got.Get("ruleName"))
	assert.Equal(t, []string{"team=payments", "env=~prod.*"}, got["label"])
	assert.Equal(t, "annotation:runbook_url", got.Get("missingField"))
	assert.Equal(t, "enforced", got.Get("enforcement"))
	assert.Equal(t, "25", got.Get("limit"))
	assert.False(t, got.Has("offset"))
}

func TestQualityListNoFlagsSendsDefaultLimit(t *testing.T) {
	setAgentMode(t, true)

	var rawQuery string
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		rawQuery = r.URL.RawQuery
		writeJSON(w, sampleQualityList())
	})

	_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.NoError(t, err)
	assert.Equal(t, "limit=50", rawQuery)
}

func TestQualityListAllPagesThroughCap(t *testing.T) {
	setAgentMode(t, true)

	const totalRules = 1100
	var offsets []string
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "500", q.Get("limit"))
		offsets = append(offsets, q.Get("offset"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		end := min(offset+500, totalRules)
		score := 4.0
		page := alert.QualityList{NonCompliant: totalRules, Matched: totalRules, Total: 2000, ComplianceScore: &score}
		for i := offset; i < end; i++ {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "--team", "t1", "-o", "json"}, "")
	require.NoError(t, err)

	assert.Equal(t, []string{"", "500", "1000"}, offsets)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["rules"].([]any)
	require.True(t, ok)
	assert.Len(t, rules, totalRules)
	assert.InDelta(t, totalRules, doc["nonCompliant"], 0)
}

func TestQualityListAllOnExactMultipleEndsOnEmptyPage(t *testing.T) {
	setAgentMode(t, true)

	calls := 0
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		page := alert.QualityList{NonCompliant: 500, Matched: 500, Total: 500}
		if r.URL.Query().Get("offset") == "" {
			for i := range 500 {
				page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
			}
		}
		writeJSON(w, page)
	})

	_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all"}, "")
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
}

func TestQualityListAllIgnoresReportedCount(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		// The reported count is wrong (0), the pages are not.
		page := alert.QualityList{NonCompliant: 0, Total: 700}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		for i := offset; i < min(offset+500, 700); i++ {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "-o", "json"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["rules"].([]any)
	require.True(t, ok)
	assert.Len(t, rules, 700)
}

func TestQualityListAllFailsOnShortPageBelowReportedCount(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		// The endpoint serves 100 rows per page whatever limit is asked for.
		page := alert.QualityList{NonCompliant: 400, Matched: 250, Total: 400}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		for i := offset; i < min(offset+100, 250); i++ {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all"}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "fetched 100 of 250")
	assert.Empty(t, stdout)
}

func TestQualityListAllFilteredMatchedBelowNonCompliant(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		page := alert.QualityList{NonCompliant: 900, Matched: 120, Total: 2000}
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		for i := offset; i < min(offset+500, 120); i++ {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "-o", "json"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["rules"].([]any)
	require.True(t, ok)
	assert.Len(t, rules, 120)
}

func TestQualityListAllToleratesShrinkingMatched(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		// Rules were fixed between pages, so the count drops to what was already fetched.
		matched := int64(900)
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		page := alert.QualityList{NonCompliant: 900, Total: 900}
		if offset > 0 {
			matched = 500
		} else {
			for i := range 500 {
				page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
			}
		}
		page.Matched = matched
		writeJSON(w, page)
	})

	_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "-o", "json"}, "")
	require.NoError(t, err)
}

func TestQualityListMissingResponseFieldFails(t *testing.T) {
	setAgentMode(t, true)

	for _, key := range []string{"rules", "nonCompliant", "total", "matched"} {
		t.Run(key, func(t *testing.T) {
			loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				doc := map[string]any{"rules": []any{}, "nonCompliant": 0, "total": 0, "matched": 0}
				delete(doc, key)
				writeJSON(w, doc)
			})
			for _, args := range [][]string{{"list"}, {"list", "--all"}} {
				stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args, "")
				require.Error(t, err)
				assert.Contains(t, err.Error(), key)
				assert.Empty(t, stdout)
			}
		})
	}
}

func TestQualityListAllFailsWhenEndpointIgnoresOffset(t *testing.T) {
	setAgentMode(t, true)

	calls := 0
	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		calls++
		page := alert.QualityList{NonCompliant: 5000, Total: 5000}
		for i := range 500 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all"}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not advancing")
	assert.Equal(t, 2, calls)
	assert.Empty(t, stdout)
}

func TestQualityListPartialPageDiscloses(t *testing.T) {
	setAgentMode(t, true)

	for name, tc := range map[string]struct {
		args []string
		argv []string
		page int
	}{
		"default limit":        {args: []string{"list"}, page: 50, argv: []string{"gcx", "alert", "quality", "list", "--team", "t1"}},
		"explicit limit":       {args: []string{"list", "--limit", "3"}, page: 3, argv: []string{"gcx", "alert", "quality", "list", "--team", "t1", "--limit", "3"}},
		"explicit limit equal": {args: []string{"list", "--limit=3"}, page: 3, argv: []string{"gcx", "alert", "quality", "list", "--team", "t1", "--limit=3"}},
	} {
		t.Run(name, func(t *testing.T) {
			saved := os.Args
			os.Args = tc.argv
			t.Cleanup(func() { os.Args = saved })

			loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				page := alert.QualityList{NonCompliant: 800, Matched: 800, Total: 900}
				for i := range tc.page {
					page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
				}
				writeJSON(w, page)
			})

			stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), tc.args, "")
			require.NoError(t, err)

			doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
			require.True(t, ok)
			meta, ok := doc["list_meta"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, true, meta["truncated"])
			assert.InDelta(t, tc.page, meta["returned"], 0)
			assert.Equal(t, "gcx alert quality list --team t1 --all", meta["continue"])
			assert.NotContains(t, meta, "cap")
			assert.Contains(t, stderr, "--all")
		})
	}
}

func TestQualityListPartialPageJSONProjection(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		page := alert.QualityList{NonCompliant: 800, Matched: 800, Total: 900}
		for i := range 3 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i), Title: "t"})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--limit", "3", "--json", "ruleUID"}, "")
	require.NoError(t, err)

	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["rules"].([]any)
	require.True(t, ok)
	require.Len(t, rules, 3)
	assert.Equal(t, map[string]any{"ruleUID": "rule-0"}, rules[0])
	assert.Contains(t, doc, "list_meta")
}

func TestQualityListCompletePageHasNoListMeta(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, sampleQualityList())
	})

	stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--limit", "2"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, doc, "list_meta")
	assert.Empty(t, stderr)
}

func TestQualityListEmptyIsJSONArray(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, alert.QualityList{Total: 3})
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []any{}, doc["rules"])
	assert.NotContains(t, doc, "complianceScore")
}

func TestQualityListHumanTable(t *testing.T) {
	setAgentMode(t, false)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, sampleQualityList())
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.NoError(t, err)

	assert.Contains(t, stdout, "Compliance score: 7.5 / 10")
	assert.Contains(t, stdout, "Non-compliant rules before filters: 2 of 8")
	assert.Contains(t, stdout, "rule-1")
	assert.Contains(t, stdout, "terraform")
	assert.Contains(t, stdout, "annotation:runbook_url!, label:team")
}

func TestQualityListEndpointErrorFails(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"failed to read the alert rule quality policy"}`))
	})

	for _, args := range [][]string{{"list"}, {"list", "--all"}} {
		stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args, "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "list non-compliant rules: ")
		assert.Contains(t, err.Error(), "failed to read the alert rule quality policy")
		_, ok := errors.AsType[*gcxerrors.HTTPStatusError](err)
		assert.True(t, ok)
		assert.Empty(t, stdout)
	}
}

func TestQualityListNotFoundHints(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})

	_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.Error(t, err)
	d := fail.ErrorToDetailedError(err)
	assert.Contains(t, strings.Join(d.Suggestions, " "), "alerting.ruleQuality")
}

func TestQualityListFlagValidation(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected API call: %s", r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	})

	for name, args := range map[string][]string{
		"all with limit":  {"list", "--all", "--limit", "10"},
		"limit over cap":  {"list", "--limit", "501"},
		"bad enforcement": {"list", "--enforcement", "nope"},
		"negative limit":  {"list", "--limit", "-1"},
		"limit zero":      {"list", "--limit", "0"},
		"empty folder":    {"list", "--folder", ""},
		"empty team":      {"list", "--team="},
		"empty group":     {"list", "--group", ""},
		"empty rule name": {"list", "--rule-name", ""},
		"bad missing":     {"list", "--missing", "runbook_url"},
		"empty missing":   {"list", "--missing", ""},
		"empty enforce":   {"list", "--enforcement", ""},
		"empty label":     {"list", "--label", ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args, "")
			require.Error(t, err)
		})
	}
}
