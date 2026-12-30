package prometheus_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/agent"
	dsprometheus "github.com/grafana/gcx/internal/datasources/prometheus"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/grafana/gcx/internal/query/prometheus"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchCmds_NextFollowsSavedCursors(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","score":0.9}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2","score":0.8}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
		[]string{`{"results":[{"name":"up3","score":0.7}]}`, `{"status":"success","has_more":false}`},
	)

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json", "--include-score", "--limit", "1", "--since", "7d")
	require.NoError(t, err)
	assert.Equal(t, "1", p.lastQuery().Get("limit"))
	assert.Contains(t, stdout, `"continue": "test search-metric-names -d prom-uid --context=default --output=json --include-score --cursor c1"`,
		"the continuation drops EXPR, --limit and --since, because the cursor holds them")
	assert.NotContains(t, stdout, `"retry"`)
	assert.Contains(t, stderr, "test search-metric-names -d prom-uid --context=default --output=json --include-score --next")
	assert.NotContains(t, stderr, "--cursor")

	// The table output shows SCORE because --next restores --include-score
	// from the saved cursor.
	stdout, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
	assert.Contains(t, stdout, "SCORE")
	assert.Contains(t, stdout, "up2")

	stdout, stderr, err = p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c2"}}, p.lastQuery())
	assert.NotContains(t, stdout, "list_meta")
	assert.Empty(t, stderr)

	// The last page was complete, so its cursor was deleted.
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage, "a missing saved cursor is a missing input, so it exits 2")
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
	assert.Contains(t, usage.Suggestions[0], "Run the search without --next first: test search-metric-names [EXPR] [flags]")
	assert.Len(t, p.queries, 3, "--next without a saved cursor sends no request")
}

// TestSearchCmds_CursorFlagSendsOnlyTheCursor proves a --cursor request sends
// only the cursor and leaves the saved cursors alone: its cursor can belong to
// another LABEL than the one given.
func TestSearchCmds_CursorFlagSendsOnlyTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"value":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"value":"b"}]}`, `{"status":"success","has_more":true,"next_cursor":"c3"}`},
	)
	_, _, err := p.run("search-label-values", "job", "-d", "prom-uid")
	require.NoError(t, err)

	stdout, stderr, err := p.run("search-label-values", "instance", "-d", "prom-uid", "-o", "json", "--cursor", "c2")
	require.NoError(t, err)
	assert.Equal(t, "/api/datasources/uid/prom-uid/resources/api/v1/search/label_values", p.paths[1])
	assert.Equal(t, url.Values{"cursor": []string{"c2"}}, p.lastQuery(), "the cursor holds the label, so the request does not send it")
	assert.Contains(t, stdout, `"continue": "test search-label-values -d prom-uid --context=default --output=json --cursor c3 -- instance"`)
	assert.Contains(t, stderr, "--cursor c3", "nothing is saved, so the hint gives the cursor itself")
	assert.NotContains(t, stderr, "--next")

	_, _, err = p.run("search-label-values", "instance", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
	_, _, err = p.run("search-label-values", "job", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_ContinuationOfADashLabelRuns proves both continuation forms
// run for a label that starts with "-": the label goes after "--", so the
// command does not read it as a flag.
func TestSearchCmds_ContinuationOfADashLabelRuns(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"value":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	stdout, stderr, err := p.run("search-label-values", "-d", "prom-uid", "-o", "json", "--", "-synthetic")
	require.NoError(t, err)
	assert.Equal(t, "-synthetic", p.lastQuery().Get("label"))
	var page struct {
		ListMeta cmdio.ListMeta `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &page))
	next := regexp.MustCompile(`test search-label-values [^\n]*--next[^\n]*`).FindString(stderr)
	require.NotEmpty(t, next, stderr)

	for _, continuation := range []string{page.ListMeta.Continue, next} {
		args := strings.Fields(continuation)
		require.Equal(t, "test", args[0], continuation)
		_, _, err := p.run(args[1:]...)
		require.NoError(t, err, continuation)
		assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery(), continuation)
	}
	assert.Len(t, p.queries, 3)
}

func TestSearchCmds_SavedCursorKeyIncludesEndpointAndLabel(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"value":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)

	_, _, err := p.run("search-label-values", "job", "-d", "prom-uid")
	require.NoError(t, err)

	for _, args := range [][]string{
		{"search-label-values", "instance", "-d", "prom-uid", "--next"},
		{"search-label-names", "-d", "prom-uid", "--next"},
		{"search-label-values", "job", "-d", "other-uid", "--next"},
	} {
		_, _, err := p.run(args...)
		require.Error(t, err, args)
		assert.Contains(t, err.Error(), "no saved search cursor for --next", args)
	}

	_, _, err = p.run("search-label-values", "job", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

func TestSearchCmds_CursorModeRejectsSearchInputs(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
		// usage is true for the errors of the command's own validation. The
		// root command converts the argument errors.
		usage bool
	}{
		{"EXPR with --next", []string{"search-metric-names", "up", "--next"}, "EXPR cannot be used with --cursor or --next", false},
		{"EXPR with --cursor", []string{"search-label-names", "job", "--cursor", "c1"}, "EXPR cannot be used with --cursor or --next", false},
		{"no LABEL", []string{"search-label-values", "--next"}, "requires at least 1 arg", false},
		{"LABEL and EXPR", []string{"search-label-values", "job", "pro", "--next"}, "EXPR cannot be used with --cursor or --next", false},
		{"--search-deprecated", []string{"search-metric-names", "--next", "--search-deprecated", "up"}, "--search-deprecated cannot be used with --cursor or --next", true},
		{"--limit", []string{"search-metric-names", "--next", "--limit", "5"}, "--limit cannot be used with --cursor or --next", true},
		{"--match", []string{"search-label-names", "--cursor", "c1", "--match", `{job="api"}`}, "--match cannot be used", true},
		{"--since", []string{"search-label-values", "job", "--next", "--since", "7d"}, "--since cannot be used", true},
		{"deprecated alias", []string{"search-metric-names", "--next", "--fuzz-alg", "subsequence"}, "--fuzz-alg cannot be used", true},
		{"explicit default", []string{"search-metric-names", "--next", "--sort-by", "score"}, "--sort-by cannot be used", true},
		{"empty cursor", []string{"search-metric-names", "--cursor", ""}, "invalid --cursor: value is empty", true},
		{"both", []string{"search-metric-names", "--cursor", "c1", "--next"}, "--cursor cannot be used with --next", true},
		{"both with an empty cursor", []string{"search-metric-names", "--cursor", "", "--next"}, "--cursor cannot be used with --next", true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := newPagedSearch(t, []string{`{"results":[]}`, `{"status":"success"}`})
			_, _, err := p.run(append(tc.args, "-d", "prom-uid")...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			if tc.usage {
				var usage *gcxerrors.UsageError
				require.ErrorAs(t, err, &usage)
			}
			assert.Empty(t, p.queries, "no request is sent")
		})
	}
}

// TestSearchCmds_AgentModeHintNamesTheCursor proves agents get the --cursor
// form in the hint too: it does not depend on state a later process may not
// share.
func TestSearchCmds_AgentModeHintNamesTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	agent.SetFlag(true)

	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stderr, `"command":"test search-metric-names -d prom-uid --context=default --output=json --cursor c1"`)
	assert.NotContains(t, stderr, "--next")
}

// TestSearchCmds_AgentModeSearchKeepsTheSavedCursors proves a new search in
// agent mode does not save, replace or delete a cursor, because its output
// gives --cursor. An explicit --next in agent mode still moves the cursor.
func TestSearchCmds_AgentModeSearchKeepsTheSavedCursors(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"a1"}`},
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"go"}]}`, `{"status":"success","has_more":true,"next_cursor":"a2"}`},
		[]string{`{"results":[{"name":"go"}]}`, `{"status":"success","has_more":false}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
	)
	path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")

	agent.SetFlag(true)
	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stderr, "--cursor a1")
	for _, name := range []string{path, path + ".lock"} {
		_, err := os.Stat(name)
		require.ErrorIs(t, err, os.ErrNotExist, "an agent-mode search creates no state files")
	}
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, usage.Suggestions[0], "In agent mode a new search saves no cursor")

	agent.SetFlag(false)
	_, _, err = p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	agent.SetFlag(true)
	for _, expr := range []string{"go", "gone"} {
		_, stderr, err = p.run("search-metric-names", expr, "-d", "prom-uid")
		require.NoError(t, err)
		assert.NotContains(t, stderr, "could not", expr)
	}
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "a new search with more results and one without keep the saved cursor")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
	agent.SetFlag(false)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c2"}}, p.lastQuery(), "--next in agent mode saves the next cursor")
}

func TestSearchCmds_CursorSaveFailureIsAWarning(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	// A file where the state directory must be makes the save fail.
	stateFile := filepath.Join(t.TempDir(), "state")
	require.NoError(t, os.WriteFile(stateFile, nil, 0o600))
	t.Setenv("XDG_STATE_HOME", stateFile)

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"name": "up"`)
	assert.Contains(t, stderr, "could not save the search cursor for --next")
	assert.Contains(t, stderr, "--cursor c1", "without a saved cursor the hint gives the cursor itself")
	assert.NotContains(t, stderr, "--next\n")
}

// TestSearchCmds_ServerWithoutCursors proves that on a server release
// without cursor pagination the continuation stays the larger --limit, and
// that the search deletes the saved cursor of an earlier search, so --next
// cannot continue the wrong search.
func TestSearchCmds_ServerWithoutCursors(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"go"}]}`, `{"status":"success","has_more":true}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	stdout, _, err := p.run("search-metric-names", "go", "-d", "prom-uid", "-o", "json", "--limit", "1")
	require.NoError(t, err)
	// The --limit continuation comes from os.Args, the test binary here, so
	// its quoting depends on the OS.
	var page struct {
		ListMeta cmdio.ListMeta `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &page))
	assert.Equal(t, cmdio.BuildListLimitCommand(os.Args, 2), page.ListMeta.Continue)
	assert.NotContains(t, stdout, "--cursor")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
}

// TestSearchCmds_CursorPageWithoutNextCursorHasNoContinuation proves a
// cursor page that reports more results but omits the cursor suggests no
// command: the --limit continuation is not valid with --cursor.
func TestSearchCmds_CursorPageWithoutNextCursorHasNoContinuation(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"warnings":["next_cursor omitted: the last result of this page is an empty string"]}`},
	)

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"truncated": true`)
	assert.NotContains(t, stdout, `"continue"`)
}

// TestSearchCmds_IncompleteCursorPageKeepsTheCursor proves --next requests a
// page again when its stream was cut short.
func TestSearchCmds_IncompleteCursorPageKeepsTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"go"}]}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	_, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Contains(t, stderr, "the page was cut short. Request it again with: test search-metric-names -d prom-uid --context=default --next")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after), "the saved cursor keeps its generation")
	assert.NotContains(t, stderr, "Refine filters")
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_InterruptedCursorPageGivesARetry proves the JSON output of
// a cursor page that was cut short gives the command that requests the page
// again in retry, and no continue: a caller that adds the results of each
// continue page would add the partial results twice.
func TestSearchCmds_InterruptedCursorPageGivesARetry(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"go"}]}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	for _, args := range [][]string{
		{"search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1"},
		{"search-metric-names", "-d", "prom-uid", "-o", "json", "--next"},
	} {
		stdout, stderr, err := p.run(args...)
		require.NoError(t, err, args)
		var page struct {
			ListMeta cmdio.ListMeta `json:"list_meta"`
			Retry    string         `json:"retry"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &page), args)
		assert.Equal(t, "test search-metric-names -d prom-uid --context=default --output=json --cursor c1", page.Retry, args)
		assert.True(t, page.ListMeta.Truncated, args)
		assert.Empty(t, page.ListMeta.Continue, args)
		assert.Zero(t, page.ListMeta.Cap, "the same cursor gets the whole page, so no safety cap bounds it")
		assert.Contains(t, stderr, "the page was cut short. Request it again with: test search-metric-names -d prom-uid", args)
	}
}

// TestSearchCmds_SizeLimitedCursorPageSaysToUseASmallerLimit proves a cursor
// page that reached the response size limit does not suggest the same
// cursor: the cursor keeps its limit, so the page reaches the size limit
// again.
func TestSearchCmds_SizeLimitedCursorPageSaysToUseASmallerLimit(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	// The frames are larger than the 50 MiB response size limit together.
	// The decoder ignores the pad field, so it holds one frame at a time.
	frame := []byte(`{"results":[],"pad":"` + strings.Repeat("a", 1<<20) + `"}` + "\n")
	p.reply = func(w http.ResponseWriter, i int) bool {
		if i == 0 {
			return false
		}
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		for range 51 {
			if _, err := w.Write(frame); err != nil {
				break
			}
		}
		return true
	}
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	stdout, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--next")
	require.NoError(t, err)
	assert.Contains(t, stderr, "search response exceeded the 50 MiB limit")
	assert.Contains(t, stderr, "the page reached the response size limit. Run the search again without --next or --cursor, with a smaller --limit")
	assert.NotContains(t, stderr, "Request it again")
	assert.NotContains(t, stdout, `"continue"`)
	assert.NotContains(t, stdout, `"retry"`)
}

// TestSearchCmds_SlowNextKeepsTheNewerCursor proves a --next page does not
// replace a cursor that another search saved while the page was requested:
// gcx warns and gives the cursor itself in the hint.
func TestSearchCmds_SlowNextKeepsTheNewerCursor(t *testing.T) {
	for _, tc := range []struct {
		name string
		page []string
		hint string
	}{
		{"next page", []string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`}, "--cursor c2"},
		{"page cut short", []string{`{"results":[{"name":"up2"}]}`}, "--cursor c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newPagedSearch(t,
				[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
				tc.page,
			)
			_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
			require.NoError(t, err)

			path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")
			p.beforeReply = func(i int) {
				if i != 1 {
					return
				}
				// A newer search saves its cursor while --next waits.
				data, err := os.ReadFile(path)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), `"cursor": "c1"`, `"cursor": "b1"`, 1)), 0o600))
			}
			_, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--next")
			require.NoError(t, err)
			assert.Contains(t, stderr, "could not save the search cursor for --next: another search")
			assert.Contains(t, stderr, tc.hint)
			p.beforeReply = nil

			_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
			require.NoError(t, err)
			assert.Equal(t, url.Values{"cursor": []string{"b1"}}, p.lastQuery())
		})
	}
}

// TestSearchCmds_SlowNextKeepsARestartedSearch proves a --next page of an
// older search does not move or delete the cursor of the same search run
// again: with a fixed time range the server gives it the same cursor.
func TestSearchCmds_SlowNextKeepsARestartedSearch(t *testing.T) {
	for _, tc := range []struct {
		name string
		page []string
		warn bool
	}{
		{"next page", []string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`}, true},
		{"last page", []string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":false}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := []string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`}
			p := newPagedSearch(t, first, first, tc.page, first)
			path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")
			readGeneration := func() string { return savedGeneration(t) }
			// setGeneration also runs in the server goroutine, so it does not
			// stop the test.
			setGeneration := func(g string) {
				data, err := os.ReadFile(path)
				if assert.NoError(t, err) {
					assert.NoError(t, os.WriteFile(path, savedGenerationField.ReplaceAll(data, []byte(`"generation": "`+g+`"`)), 0o600))
				}
			}
			_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--from", "1", "--to", "2")
			require.NoError(t, err)
			older := readGeneration()
			_, _, err = p.run("search-metric-names", "up", "-d", "prom-uid", "--from", "1", "--to", "2")
			require.NoError(t, err)
			restarted := readGeneration()
			require.NotEqual(t, older, restarted, "each new search saves a new generation")

			// --next continues the older search. The search runs again while
			// --next waits, and the server gives it the same cursor.
			setGeneration(older)
			p.beforeReply = func(i int) {
				if i == 2 {
					setGeneration(restarted)
				}
			}
			_, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--next")
			require.NoError(t, err)
			if tc.warn {
				assert.Contains(t, stderr, "could not save the search cursor for --next: another search")
			} else {
				assert.NotContains(t, stderr, "could not")
			}
			p.beforeReply = nil

			assert.Equal(t, restarted, readGeneration())
			_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
			require.NoError(t, err)
			assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
		})
	}
}

// TestSearchCmds_NextKeepsTheGeneration proves the pages of --next keep the
// generation of the search that they continue.
func TestSearchCmds_NextKeepsTheGeneration(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
	)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	generation := savedGeneration(t)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, generation, savedGeneration(t))
}

var savedGenerationField = regexp.MustCompile(`"generation": "([^"]*)"`)

// savedGeneration returns the generation of the one saved cursor.
func savedGeneration(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json"))
	require.NoError(t, err)
	m := savedGenerationField.FindSubmatch(data)
	require.NotNil(t, m, string(data))
	require.NotEmpty(t, m[1])
	return string(m[1])
}

// TestSearchCmds_FieldDiscoveryKeepsTheCursor proves --json list, which
// prints field names and not the page, does not move the saved cursor.
func TestSearchCmds_FieldDiscoveryKeepsTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
	)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	stdout, stderr, err := p.run("search-metric-names", "-d", "prom-uid", "--next", "--json", "list")
	require.NoError(t, err)
	assert.Contains(t, stdout, "name")
	assert.NotContains(t, stdout, "up2")
	assert.Empty(t, stderr, "the page is not shown, so no command for the next page is")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_FieldSelectionKeepsAPageWithWarnings proves --json selects
// fields from each result, and keeps list_meta, when the page has warnings.
func TestSearchCmds_FieldSelectionKeepsAPageWithWarnings(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","score":0.9}]}`, `{"status":"success","has_more":true,"next_cursor":"c1","warnings":["slow"]}`},
	)
	stdout, _, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--json", "name")
	require.NoError(t, err)
	var page struct {
		Results  []map[string]any `json:"results"`
		ListMeta map[string]any   `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &page), stdout)
	assert.Equal(t, []map[string]any{{"name": "up"}}, page.Results)
	assert.Contains(t, page.ListMeta["continue"], "--cursor c1")
}

func TestSearchCmds_CursorFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	info, err := os.Stat(filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

// TestSearchCmds_FailedWriteKeepsTheCursor proves the cursor changes only
// after the page is written: --next must not skip a page nobody saw.
func TestSearchCmds_FailedWriteKeepsTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	_, err = p.runTo(failingWriter{}, "search-metric-names", "-d", "prom-uid", "--next", "-o", "json")
	require.Error(t, err)

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_CursorOfOlderSearchKeepsTheSavedCursor proves a --cursor
// page of an older search, complete or not, does not change the cursor that
// --next keeps for the most recent search.
func TestSearchCmds_CursorOfOlderSearchKeepsTheSavedCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"go"}]}`, `{"status":"success","has_more":true,"next_cursor":"b1"}`},
		[]string{`{"results":[{"name":"up8"}]}`, `{"status":"success","has_more":true,"next_cursor":"a2"}`},
		[]string{`{"results":[{"name":"up9"}]}`, `{"status":"success","has_more":false}`},
		[]string{`{"results":[{"name":"go2"}]}`, `{"status":"success","has_more":false}`},
	)

	_, _, err := p.run("search-metric-names", "go", "-d", "prom-uid")
	require.NoError(t, err)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", "a1")
	require.NoError(t, err)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--cursor", "a2")
	require.NoError(t, err)

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"b1"}}, p.lastQuery())
}

// TestSearchCmds_CorruptCursorFile proves a state file that does not parse
// fails --next with the way out, and that the next search replaces it with
// one warning.
func TestSearchCmds_CorruptCursorFile(t *testing.T) {
	p := newPagedSearch(t, []string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":false}`})
	path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte("{not json"), 0o600))

	_, _, err := p.run("search-metric-names", "-d", "prom-uid", "--next")
	var usage *gcxerrors.UsageError
	require.ErrorAs(t, err, &usage)
	assert.Contains(t, err.Error(), "delete the file to reset --next")
	assert.Empty(t, p.queries)

	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	assert.Contains(t, stderr, path+" did not parse, so gcx replaced it")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.JSONEq(t, `{"cursors":null}`, string(data))

	_, stderr, err = p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	assert.Empty(t, stderr, "the replaced file parses, so the next search does not warn")
}

// TestSearchCmds_CursorIgnoredSaysToUseLimit proves a server release
// without cursor pagination fails a cursor request instead of printing the
// unfiltered results it sends.
func TestSearchCmds_CursorIgnoredSaysToUseLimit(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","warnings":["ignored unknown parameters: \"cursor\""]}`},
	)

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "--cursor", "c1")
	require.ErrorIs(t, err, prometheus.ErrCursorIgnored)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Equal(t, gcxerrors.SummaryEndpointNotAvailable, detailed.Summary)
	require.Len(t, detailed.Suggestions, 1)
	assert.Contains(t, detailed.Suggestions[0], "without --next or --cursor, with a larger --limit: test search-metric-names [EXPR] [flags]")
	assert.Empty(t, stdout)
}

// TestSearchCmds_StreamErrorOnNextIsNotBlamedOnTheCursor proves a bad_data
// error inside a 200 stream is not reported as a refused cursor.
func TestSearchCmds_StreamErrorOnNextIsNotBlamedOnTheCursor(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"error","errorType":"bad_data","error":"too many series"}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "too many series")
	assert.NotContains(t, err.Error(), "refused the saved cursor")
}

// TestSearchCmds_SavedCursorsOfSeveralSearches proves the cursor file keeps
// one cursor per key: a search saves or deletes only its own cursor.
func TestSearchCmds_SavedCursorsOfSeveralSearches(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"m1"}`},
		[]string{`{"results":[{"name":"job"}]}`, `{"status":"success","has_more":true,"next_cursor":"l1"}`},
		[]string{`{"results":[{"name":"up2"}]}`, `{"status":"success","has_more":false}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	_, _, err = p.run("search-label-names", "job", "-d", "prom-uid")
	require.NoError(t, err)

	// The last page of the metric-names search deletes only its cursor.
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"m1"}}, p.lastQuery())

	_, _, err = p.run("search-label-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"l1"}}, p.lastQuery())

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
}

// TestSearchCmds_SavedCursorKeyIncludesContext proves two contexts that use
// the same datasource UID do not share a cursor: --next must not send the
// cursor of one server to another.
func TestSearchCmds_SavedCursorKeyIncludesContext(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	grafana := `
    grafana:
      server: "` + p.serverURL + `"
      token: "test-token"
      org-id: 1
      tls:
        insecure-skip-verify: true`
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p.configFile, []byte("contexts:\n  a:"+grafana+"\n  b:"+grafana+"\ncurrent-context: a\n"), 0o600))

	p.contextName = "a"
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	p.contextName = "b"
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")

	p.contextName = "a"
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_ContinuationNamesTheContext proves the continuation commands
// keep the Grafana of their search when the current context changes: the
// Grafana of another context can have a datasource with the same UID, and it
// would accept the cursor.
func TestSearchCmds_ContinuationNamesTheContext(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	grafana := func(server string) string {
		return fmt.Sprintf("\n    grafana:\n      server: %q\n      token: \"test-token\"\n      org-id: 1\n      tls:\n        insecure-skip-verify: true", server)
	}
	writeConfig := func(current string) {
		// Nothing listens on port 1, so a request to context b fails.
		content := "contexts:\n  a:" + grafana(p.serverURL) + "\n  b:" + grafana("https://127.0.0.1:1") + "\ncurrent-context: " + current + "\n"
		require.NoError(t, os.WriteFile(p.configFile, []byte(content), 0o600))
	}
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	writeConfig("a")

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	var page struct {
		ListMeta cmdio.ListMeta `json:"list_meta"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &page))
	assert.Equal(t, "test search-metric-names -d prom-uid --context=a --output=json --cursor c1", page.ListMeta.Continue)
	next := regexp.MustCompile(`test search-metric-names [^\n]*--next`).FindString(stderr)
	assert.Equal(t, "test search-metric-names -d prom-uid --context=a --output=json --next", next)

	writeConfig("b")
	for _, continuation := range []string{page.ListMeta.Continue, next} {
		_, _, err := p.run(strings.Fields(continuation)[1:]...)
		require.NoError(t, err, continuation)
		assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery(), continuation)
	}

	_, stderr, err = p.run("search-metric-names", "up", "-d", "prom-uid", "--context", "a")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(stderr, "--context=a"), "the continuation gives an explicit --context once: %s", stderr)
	assert.Len(t, p.queries, 4)
}

// TestSearchCmds_ContinuationOmitsAContextFromEnvVars proves the continuation
// commands give no --context when the config files do not hold the context.
// The env var overrides then create it, and --context cannot select it.
func TestSearchCmds_ContinuationOmitsAContextFromEnvVars(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(p.configFile, []byte("contexts: {}\n"), 0o600))
	t.Setenv("GRAFANA_SERVER", p.serverURL)
	t.Setenv("GRAFANA_TOKEN", "test-token")
	t.Setenv("GRAFANA_ORG_ID", "1")
	t.Setenv("GRAFANA_TLS_CA_FILE", p.caFile)

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "test search-metric-names -d prom-uid --output=json --cursor c1"`)
	assert.NotContains(t, stderr, "--context")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "-o", "json", "--cursor", "c1")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_CursorKeyHasServerAndOrg proves --next does not send the
// cursor of one Grafana to another when the context name stays the same.
func TestSearchCmds_CursorKeyHasServerAndOrg(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	writeConfig := func(server string, orgID int) {
		grafana := fmt.Sprintf("\n    grafana:\n      server: %q\n      token: \"test-token\"\n      org-id: %d\n      tls:\n        insecure-skip-verify: true", server, orgID)
		require.NoError(t, os.WriteFile(p.configFile, []byte("contexts:\n  a:"+grafana+"\ncurrent-context: a\n"), 0o600))
	}
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	p.contextName = "a"
	writeConfig(p.serverURL, 1)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	for _, cfg := range []struct {
		server string
		orgID  int
	}{
		{"https://other.example", 1},
		{p.serverURL, 2},
	} {
		writeConfig(cfg.server, cfg.orgID)
		_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
		require.Error(t, err, cfg)
		assert.Contains(t, err.Error(), "no saved search cursor for --next", cfg)
	}
	assert.Len(t, p.queries, 1, "a --next without a saved cursor sends no request")

	writeConfig(p.serverURL, 1)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_CursorFileHasNoUserinfo proves a password in the server URL
// is not written to the cursors file, and that --next still finds the
// cursor.
func TestSearchCmds_CursorFileHasNoUserinfo(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	server := strings.Replace(p.serverURL, "https://", "https://test-user:test-pw@", 1)
	grafana := fmt.Sprintf("\n    grafana:\n      server: %q\n      token: \"test-token\"\n      org-id: 1\n      tls:\n        insecure-skip-verify: true", server)
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	p.contextName = "a"
	require.NoError(t, os.WriteFile(p.configFile, []byte("contexts:\n  a:"+grafana+"\ncurrent-context: a\n"), 0o600))

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	data, err := os.ReadFile(filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json"))
	require.NoError(t, err)
	assert.NotContains(t, string(data), "test-user")
	assert.NotContains(t, string(data), "test-pw")
	assert.Contains(t, string(data), `"server": "`+p.serverURL+`"`)

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_CursorKeyHasRequestHost proves --next does not send the
// cursor to another OAuth proxy when only the proxy endpoint changes.
func TestSearchCmds_CursorKeyHasRequestHost(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	writeConfig := func(proxy string) {
		grafana := fmt.Sprintf("\n    grafana:\n      server: \"https://grafana.example\"\n      proxy-endpoint: %q\n      oauth-token: \"gat_test\"\n      oauth-token-expires-at: \"2099-01-01T00:00:00Z\"\n      org-id: 1\n      tls:\n        insecure-skip-verify: true", proxy)
		require.NoError(t, os.WriteFile(p.configFile, []byte("contexts:\n  a:"+grafana+"\ncurrent-context: a\n"), 0o600))
	}
	p.configFile = filepath.Join(t.TempDir(), "config.yaml")
	p.contextName = "a"
	// Both URLs reach the test server, so only the key can stop --next.
	otherProxy := strings.Replace(p.serverURL, "127.0.0.1", "localhost", 1)
	require.NotEqual(t, p.serverURL, otherProxy)
	writeConfig(p.serverURL)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	require.Len(t, p.paths, 1)
	require.True(t, strings.HasPrefix(p.paths[0], "/api/cli/v1/proxy/"), p.paths[0])

	writeConfig(otherProxy)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
	assert.Len(t, p.queries, 1, "a --next without a saved cursor sends no request")

	writeConfig(p.serverURL)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_EmptySavedCursorIsNotFound proves --next does not send a
// new search without its terms and filters when the saved cursor is empty.
func TestSearchCmds_EmptySavedCursorIsNotFound(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)

	path := filepath.Join(os.Getenv("XDG_STATE_HOME"), "gcx", "search-cursors.json")
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(data), `"cursor": "c1"`)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(data), `"cursor": "c1"`, `"cursor": ""`, 1)), 0o600))

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no saved search cursor for --next")
	assert.Len(t, p.queries, 1, "--next sends no request")
}

// TestSearchCmds_NextRejectsChangedIncludeFlags proves --next does not show
// columns that the server does not fill: the cursor holds the include flags.
func TestSearchCmds_NextRejectsChangedIncludeFlags(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--include-metadata")
	require.NoError(t, err)

	for _, flag := range []string{"--include-score", "--include-metadata=false"} {
		_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next", flag)
		var usage *gcxerrors.UsageError
		require.ErrorAs(t, err, &usage, flag)
		assert.Contains(t, err.Error(), "does not match the search that --next continues", flag)
	}
	assert.Len(t, p.queries, 1, "a rejected --next sends no request")

	// Include flags with the values of the saved search are accepted.
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next", "--include-metadata", "--include-score=false")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c1"}}, p.lastQuery())
}

// TestSearchCmds_NextRestoresIncludeMetadata proves --next shows the metadata
// columns of a search with --include-metadata, and saves the flag again for
// the page after.
func TestSearchCmds_NextRestoresIncludeMetadata(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up","type":"gauge"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{`{"results":[{"name":"up2","type":"counter"}]}`, `{"status":"success","has_more":true,"next_cursor":"c2"}`},
		[]string{`{"results":[{"name":"up3","type":"gauge"}]}`, `{"status":"success","has_more":false}`},
	)
	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid", "--include-metadata")
	require.NoError(t, err)

	stdout, _, err := p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Contains(t, stdout, "TYPE")
	assert.Contains(t, stdout, "counter")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next", "--include-metadata")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"c2"}}, p.lastQuery())
}

// TestSearchCmds_ContinuationKeepsTheInvokedExecutable proves the continue
// command runs the executable that ran the search, not a gcx on PATH.
func TestSearchCmds_ContinuationKeepsTheInvokedExecutable(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
	)
	os.Args = []string{"./bin/test"}

	stdout, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "./bin/test search-metric-names -d prom-uid --context=default --output=json --cursor c1"`)
	assert.Contains(t, stderr, "./bin/test search-metric-names -d prom-uid --context=default --output=json --next")
}

func TestSearchCmds_CursorDeleteFailureIsAWarning(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":false}`},
	)
	// A directory where the cursor file must be makes the delete fail. A file
	// in place of the state directory does not: on Windows the read of a
	// path through a file reports that the path does not exist.
	stateDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "gcx", "search-cursors.json"), 0o700))
	t.Setenv("XDG_STATE_HOME", stateDir)

	_, stderr, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	assert.Contains(t, stderr, "could not delete the saved search cursor, so --next can still use it")
	assert.NotContains(t, stderr, "could not save")
}

// TestSearchCmds_RefusedSavedCursorSaysHowToStartAgain proves a 400 on a
// --next request tells the user to start a new search.
func TestSearchCmds_RefusedSavedCursorSaysHowToStartAgain(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"up"}]}`, `{"status":"success","has_more":true,"next_cursor":"c1"}`},
		[]string{"400", `{"status":"error","errorType":"bad_data","error":"invalid cursor"}`},
	)

	_, _, err := p.run("search-metric-names", "up", "-d", "prom-uid")
	require.NoError(t, err)
	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "run the search without --next to start a new one")
	assert.Contains(t, err.Error(), "invalid cursor")
}

// TestSearchCmds_CursorFlagIsHidden proves operators see only --next: help
// text does not show --cursor, and the flag still works.
func TestSearchCmds_CursorFlagIsHidden(t *testing.T) {
	for _, newCmd := range []func(*providers.ConfigLoader) *cobra.Command{
		dsprometheus.SearchMetricNamesCmd,
		dsprometheus.SearchLabelNamesCmd,
		dsprometheus.SearchLabelValuesCmd,
	} {
		cmd := newCmd(&providers.ConfigLoader{})
		require.NotNil(t, cmd.Flags().Lookup("cursor"), cmd.Name())
		assert.True(t, cmd.Flags().Lookup("cursor").Hidden, cmd.Name())
		assert.NotContains(t, cmd.Long, "--cursor", cmd.Name())
		assert.NotContains(t, cmd.Example, "--cursor", cmd.Name())
		assert.NotContains(t, cmd.UsageString(), "--cursor", cmd.Name())
		assert.Contains(t, cmd.UsageString(), "--next", cmd.Name())
	}
}

// TestSearchCmds_ExpressionThenNext proves --next continues an expression
// search: the cursor holds the expression, so the --next request and the
// continuation carry no EXPR.
func TestSearchCmds_ExpressionThenNext(t *testing.T) {
	p := newPagedSearch(t,
		[]string{`{"results":[{"name":"a"}]}`, `{"status":"success","has_more":true,"next_cursor":"e1"}`},
		[]string{`{"results":[{"name":"b"}]}`, `{"status":"success","has_more":false}`},
	)

	stdout, stderr, err := p.run("search-metric-names", "a AND NOT b", "-d", "prom-uid", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, stdout, `"continue": "test search-metric-names -d prom-uid --context=default --output=json --cursor e1"`)
	assert.Contains(t, stderr, "test search-metric-names -d prom-uid --context=default --output=json --next")

	_, _, err = p.run("search-metric-names", "-d", "prom-uid", "--next")
	require.NoError(t, err)
	assert.Equal(t, url.Values{"cursor": []string{"e1"}}, p.lastQuery())
}
