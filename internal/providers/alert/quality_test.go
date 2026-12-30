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
		Total:           8,
		Matched:         2,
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
	assert.Len(t, doc, 4)
	assert.Equal(t, "gcx.list", doc["type"])
	assert.Equal(t, "1", doc["schema_version"])
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"complianceScore": 7.5, "nonCompliant": float64(2), "total": float64(8)}, meta["context"])
	assert.Equal(t, map[string]any{"returned": float64(2), "total": float64(2)}, meta["counts"])
	assert.Equal(t, false, meta["truncated"])
	assert.Nil(t, meta["next"])
	rules, ok := doc["items"].([]any)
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

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{
		"list",
		"--folder", "Operations/Payments",
		"--team", "t1",
		"--group", "g1",
		"--rule-name", "r1",
		"--label", "team=payments",
		"--label", "env=~prod.*",
		"--label", " region != a=~b ",
		"--label", "flavor!~(dev|test)",
		"--label", "optional=",
		"--label", `note="prod"`,
		"--missing", "annotation:runbook_url",
		"--enforcement", "enforced",
		"--limit", "25",
	}, "")
	require.NoError(t, err)

	assert.Equal(t, "Operations/Payments", got.Get("folder"))
	assert.Equal(t, "t1", got.Get("team"))
	assert.Equal(t, "g1", got.Get("group"))
	assert.Equal(t, "r1", got.Get("ruleName"))
	assert.Equal(t, []string{"team=payments", "env=~prod.*", " region != a=~b ", "flavor!~(dev|test)", "optional=", `note="prod"`}, got["label"])
	assert.Equal(t, "annotation:runbook_url", got.Get("missingField"))
	assert.False(t, got.Has("missing"))
	assert.Equal(t, "enforced", got.Get("enforcement"))
	assert.Equal(t, "25", got.Get("limit"))
	assert.False(t, got.Has("offset"))
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	filters, ok := meta["filters"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{
		"--folder": "Operations/Payments", "--team": "t1", "--group": "g1", "--rule-name": "r1",
		"--label":   []any{"team=payments", "env=~prod.*", " region != a=~b ", "flavor!~(dev|test)", "optional=", `note="prod"`},
		"--missing": "annotation:runbook_url", "--enforcement": "enforced",
	}, filters["applied"])
	assert.Equal(t, []any{"--enforcement", "--folder", "--group", "--label", "--missing", "--rule-name", "--team"}, filters["available"])
	assert.Equal(t, map[string]any{"requested": float64(25), "hardcap": nil}, meta["limits"])
}

func TestQualityListSendsDefaultLimit(t *testing.T) {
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
		assert.Equal(t, "t1", q.Get("team"))
		offsets = append(offsets, q.Get("offset"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		end := min(offset+500, totalRules)
		score := 4.0
		page := alert.QualityList{NonCompliant: totalRules, Total: 2000, Matched: totalRules, ComplianceScore: &score}
		for i := offset; i < end; i++ {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "--team", "t1", "-o", "json"}, "")
	require.NoError(t, err)

	assert.Equal(t, []string{"", "500", "1000"}, offsets)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["items"].([]any)
	require.True(t, ok)
	assert.Len(t, rules, totalRules)
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"returned": float64(totalRules), "total": float64(totalRules)}, meta["counts"])
	assert.Equal(t, map[string]any{"requested": nil, "hardcap": nil}, meta["limits"])
	assert.Equal(t, false, meta["truncated"])
	assert.Nil(t, meta["next"])
	assert.Empty(t, stderr)
}

func TestQualityListAllDisclosesShortResult(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		page := alert.QualityList{NonCompliant: 300, Total: 400, Matched: 250}
		for i := range 100 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all", "--team", "t1"}, "")
	require.NoError(t, err)

	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.Len(t, doc["items"], 100)
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, meta["truncated"])
	assert.Equal(t, map[string]any{"returned": float64(100), "total": float64(250)}, meta["counts"])
	assert.Equal(t, map[string]any{"requested": nil, "hardcap": nil}, meta["limits"])
	assert.Nil(t, meta["next"])

	hint, ok := decodeSingleJSONDocument(t, stderr).(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "hint", hint["class"])
	assert.Contains(t, hint["summary"], "100 of 250")
	assert.NotContains(t, hint, "command")
}

func TestQualityListAllOnExactMultipleEndsOnEmptyPage(t *testing.T) {
	setAgentMode(t, true)

	calls := 0
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		page := alert.QualityList{NonCompliant: 500, Total: 500, Matched: 500}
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
		page := alert.QualityList{NonCompliant: 0, Total: 700, Matched: 700}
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
	rules, ok := doc["items"].([]any)
	require.True(t, ok)
	assert.Len(t, rules, 700)
}

func TestQualityListMissingResponseFieldFails(t *testing.T) {
	setAgentMode(t, true)

	for _, key := range []string{"rules", "nonCompliant", "total"} {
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
		page := alert.QualityList{NonCompliant: 5000, Total: 5000, Matched: 5000}
		for i := range 500 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all"}, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate rule UID")
	assert.Equal(t, 2, calls)
	assert.Empty(t, stdout)
}

func TestQualityListAllRejectsOverlapOnFinalPage(t *testing.T) {
	setAgentMode(t, true)

	var offsets []string
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		offset := r.URL.Query().Get("offset")
		offsets = append(offsets, offset)
		page := alert.QualityList{NonCompliant: 501, Total: 501, Matched: 501}
		if offset == "" {
			for i := 1; i <= 500; i++ {
				page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
			}
		} else {
			page.Rules = []alert.QualityRule{{RuleUID: "rule-500"}}
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--all"}, "")
	require.ErrorContains(t, err, `duplicate rule UID "rule-500"`)
	assert.Contains(t, err.Error(), "retry")
	assert.Contains(t, err.Error(), "--limit")
	assert.Equal(t, []string{"", "500"}, offsets)
	assert.Empty(t, stdout)
}

func TestQualityListPartialPageDiscloses(t *testing.T) {
	setAgentMode(t, true)

	for name, tc := range map[string]struct {
		limit []string
		page  int
	}{
		"default limit":        {page: 50},
		"explicit limit":       {limit: []string{"--limit", "3"}, page: 3},
		"explicit limit equal": {limit: []string{"--limit=3"}, page: 3},
	} {
		t.Run(name, func(t *testing.T) {
			args := append([]string{"list", "--team", "t1"}, tc.limit...)
			saved := os.Args
			os.Args = append([]string{"gcx"}, args...)
			t.Cleanup(func() { os.Args = saved })

			loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				page := alert.QualityList{NonCompliant: 800, Total: 900, Matched: 700}
				for i := range tc.page {
					page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
				}
				writeJSON(w, page)
			})

			stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args, "")
			require.NoError(t, err)

			doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
			require.True(t, ok)
			meta, ok := doc["metadata"].(map[string]any)
			require.True(t, ok)
			assert.Equal(t, true, meta["truncated"])
			assert.Equal(t, map[string]any{"returned": float64(tc.page), "total": float64(700)}, meta["counts"])
			assert.Equal(t, map[string]any{"requested": float64(tc.page), "hardcap": nil}, meta["limits"])
			assert.Equal(t, "gcx list --team=t1 --all", meta["next"])
			assert.Contains(t, stderr, "--all")
		})
	}
}

func TestQualityListContinuationPreservesParsedFilters(t *testing.T) {
	setAgentMode(t, true)

	saved := os.Args
	os.Args = []string{"gcx", "list", "--rule-name", "--limit", "--label", "team=payments", "--label", "env=prod", "--limit", "1", "--"}
	t.Cleanup(func() { os.Args = saved })

	var queries []url.Values
	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		queries = append(queries, q)
		page := sampleQualityList()
		if q.Get("limit") == "1" {
			page.Rules = page.Rules[:1]
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), os.Args[1:], "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	continuation, ok := meta["next"].(string)
	require.True(t, ok)
	args := strings.Fields(continuation)
	require.NotEmpty(t, args)
	require.Equal(t, "gcx", args[0])
	_, _, err = runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args[1:], "")
	require.NoError(t, err)
	require.Len(t, queries, 2)
	assert.Equal(t, "500", queries[1].Get("limit"))
	queries[0].Del("limit")
	queries[1].Del("limit")
	assert.Equal(t, queries[0], queries[1])
}

func TestQualityListUsesMatchedCountForFilteredPage(t *testing.T) {
	setAgentMode(t, true)
	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"rules": sampleQualityList().Rules, "nonCompliant": 20, "total": 25, "matched": 2})
	})

	stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--limit", "2", "--team", "t1"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"returned": float64(2), "total": float64(2)}, meta["counts"])
	assert.Equal(t, map[string]any{"nonCompliant": float64(20), "total": float64(25)}, meta["context"])
	assert.Equal(t, false, meta["truncated"])
	assert.Empty(t, stderr)
}

func TestQualityListRejectsRouteWithoutPagingAndFiltering(t *testing.T) {
	setAgentMode(t, true)
	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"rules": sampleQualityList().Rules, "nonCompliant": 2, "total": 8})
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--team", "t1"}, "")
	require.ErrorContains(t, err, "matched")
	assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, fail.ErrorToDetailedError(err).Summary)
	assert.Empty(t, stdout)
}

func TestQualityListRejectsPageLargerThanLimit(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "3", r.URL.Query().Get("limit"))
		page := alert.QualityList{NonCompliant: 4, Total: 4, Matched: 4}
		for i := range 4 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i)})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--limit", "3"}, "")
	require.Error(t, err)
	diagnostic := fail.ErrorToDetailedError(err)
	assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, diagnostic.Summary)
	assert.Contains(t, diagnostic.Details, "4 rules for limit 3")
	assert.Contains(t, strings.Join(diagnostic.Suggestions, " "), "pagination")
	assert.Empty(t, stdout)
}

func TestQualityListPartialPageJSONProjection(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		page := alert.QualityList{NonCompliant: 800, Total: 900, Matched: 700}
		for i := range 3 {
			page.Rules = append(page.Rules, alert.QualityRule{RuleUID: "rule-" + strconv.Itoa(i), Title: "t"})
		}
		writeJSON(w, page)
	})

	stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "--limit", "3", "--json", "ruleUID"}, "")
	require.NoError(t, err)

	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	rules, ok := doc["items"].([]any)
	require.True(t, ok)
	require.Len(t, rules, 3)
	assert.Equal(t, map[string]any{"ruleUID": "rule-0"}, rules[0])
	assert.Equal(t, "gcx.list", doc["type"])
	assert.Equal(t, "1", doc["schema_version"])
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, meta["truncated"])
	assert.Equal(t, map[string]any{"returned": float64(3), "total": float64(700)}, meta["counts"])
	assert.Equal(t, map[string]any{"nonCompliant": float64(800), "total": float64(900)}, meta["context"])
}

func TestQualityListEmptyIsJSONArray(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, alert.QualityList{Total: 3})
	})

	stdout, stderr, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list"}, "")
	require.NoError(t, err)
	doc, ok := decodeSingleJSONDocument(t, stdout).(map[string]any)
	require.True(t, ok)
	assert.Equal(t, []any{}, doc["items"])
	meta, ok := doc["metadata"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"returned": float64(0), "total": float64(0)}, meta["counts"])
	assert.Equal(t, map[string]any{"nonCompliant": float64(0), "total": float64(3)}, meta["context"])
	assert.Equal(t, false, meta["truncated"])
	assert.Nil(t, meta["next"])
	assert.Empty(t, stderr)
}

func TestQualityListHumanTable(t *testing.T) {
	setAgentMode(t, false)

	loader := newQualityFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, sampleQualityList())
	})

	for _, format := range []string{"table", "wide"} {
		t.Run(format, func(t *testing.T) {
			stdout, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), []string{"list", "-o", format}, "")
			require.NoError(t, err)

			assert.Contains(t, stdout, "Compliance score: 7.5 / 10")
			assert.Contains(t, stdout, "Non-compliant rules: 2 of 8")
			assert.Contains(t, stdout, "Matching rules: 2")
			assert.Contains(t, stdout, "rule-1")
			assert.Contains(t, stdout, "terraform")
			assert.Contains(t, stdout, "annotation:runbook_url!, label:team")
			if format == "wide" {
				assert.Contains(t, stdout, "folder-1")
			} else {
				assert.NotContains(t, stdout, "folder-1")
			}
		})
	}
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
	suggestions := strings.Join(d.Suggestions, " ")
	assert.Contains(t, suggestions, "Grafana Enterprise or Grafana Cloud")
	assert.Contains(t, suggestions, "alerting.ruleQuality")
	assert.NotContains(t, suggestions, "experimental APIs")
}

func TestQualityListFlagValidation(t *testing.T) {
	setAgentMode(t, true)

	loader := newQualityFixture(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected API call: %s", r.URL)
		w.WriteHeader(http.StatusInternalServerError)
	})

	for name, args := range map[string][]string{
		"all with limit":         {"list", "--all", "--limit", "10"},
		"limit over cap":         {"list", "--limit", "501"},
		"bad enforcement":        {"list", "--enforcement", "nope"},
		"negative limit":         {"list", "--limit", "-1"},
		"limit zero":             {"list", "--limit", "0"},
		"empty folder":           {"list", "--folder", ""},
		"empty team":             {"list", "--team="},
		"empty group":            {"list", "--group", ""},
		"empty rule name":        {"list", "--rule-name", ""},
		"empty missing":          {"list", "--missing", ""},
		"empty enforce":          {"list", "--enforcement", ""},
		"empty label":            {"list", "--label", ""},
		"blank label":            {"list", "--label", "  "},
		"bare label":             {"list", "--label", "env"},
		"braced selector":        {"list", "--label", "{env=prod}"},
		"missing label name":     {"list", "--label", " =prod"},
		"invalid label regex":    {"list", "--label", "env=~("},
		"invalid repeated label": {"list", "--label", "valid=one", "--label", "env!~(", "--label", "also=valid"},
		"bare missing":           {"list", "--missing", "runbook_url"},
		"unknown kind":           {"list", "--missing", "tag:owner"},
		"missing key":            {"list", "--missing", "label:"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := runCmdSplit(t, alert.NewQualityListCommandForTest(loader), args, "")
			require.Error(t, err)
			diagnostic := fail.ErrorToDetailedError(err)
			require.NotNil(t, diagnostic.ExitCode)
			assert.Equal(t, gcxerrors.ExitUsageError, *diagnostic.ExitCode)
			assert.Equal(t, gcxerrors.SummaryInvalidCommandUsage, diagnostic.Summary)
		})
	}
}
