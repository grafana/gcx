package errortracking_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestListEnvelopeAppliedFilters pins filters.applied for the lists whose
// filters are not covered elsewhere: what the user typed is applied, sort,
// order and the project are not filters.
func TestListEnvelopeAppliedFilters(t *testing.T) {
	f := newFakeET(t)
	f.reply("GET projects/314/errors/42/events", 200, `{"events":[{"id":1,"eventId":"a1"}]}`)
	f.reply("GET projects/314/errors/42/activity", 200, `{"activity":[]}`)
	f.reply("GET projects/314/rawEvents", 200, `{"rawEvents":[]}`)
	f.reply("GET projects/314/customFields/values", 200, `{"values":[]}`)
	f.reply("GET projects/314/transactions", 200, `{"transactions":[]}`)
	filters := []string{"--jq", ".metadata.filters", "-o", "json"}

	f.runCases(t, []cliCase{
		{name: "events list", args: append([]string{"errors", "events", "list", "42", "--project", "314", "--custom-field", "release:v1", "--since", "1h"}, filters...),
			calls: []string{"GET projects/314/errors/42/events"},
			json:  `{"applied":{"--custom-field":["release:v1"],"--since":"1h"},"available":["--custom-field","--from","--since","--to"]}`},
		{name: "activity list", args: append([]string{"errors", "activity", "list", "42", "--project", "314", "--type", "comment"}, filters...),
			calls: []string{"GET projects/314/errors/42/activity"},
			json:  `{"applied":{"--type":"comment"},"available":["--type"]}`},
		{name: "raw-events list", args: append([]string{"raw-events", "list", "--project", "314", "--event-id", "E9"}, filters...),
			calls: []string{"GET projects/314/rawEvents"},
			json:  `{"applied":{"--event-id":"E9"},"available":["--event-id"]}`},
		{name: "list-values keeps its own prefix filter and not the key argument", args: append([]string{"fields", "list-values", "browser", "--project", "314", "--prefix", "Chr"}, filters...),
			calls: []string{"GET projects/314/customFields/values"},
			json:  `{"applied":{"--prefix":"Chr"},"available":["--from","--prefix","--since","--to"]}`},
		{name: "transactions has no window to narrow", args: append([]string{"transactions", "list", "--project", "314"}, filters...),
			calls: []string{"GET projects/314/transactions"}, json: `{"applied":{},"available":[]}`},
	})
}

// TestListEnvelopeCapKeepsTheBespokeTransactionsHint: a full transactions page
// is a gcx cap page whose stderr hint keeps the command's own wording.
func TestListEnvelopeCapKeepsTheBespokeTransactionsHint(t *testing.T) {
	f := newFakeET(t)
	f.reply("GET projects/314/transactions", 200, `{"transactions":[`+strings.TrimSuffix(strings.Repeat(`{"transaction":"/a"},`, 100), ",")+`]}`)
	f.runCases(t, []cliCase{
		{name: "100 transactions are cut at the API cap", args: []string{"transactions", "list", "--project", "314", "--jq", ".metadata | [.truncated, .limits.hardcap, .counts.returned, .counts.total, .next]", "-o", "json"},
			calls: []string{"GET projects/314/transactions"}, json: `[true, 100, 100, null, null]`,
			stderr: "hint: The API returns only the 100 transactions with the most events"},
		{name: "99 transactions are complete and silent", setup: func(f *fakeET) {
			f.reply("GET projects/314/transactions", 200, `{"transactions":[`+strings.TrimSuffix(strings.Repeat(`{"transaction":"/a"},`, 99), ",")+`]}`)
		}, args: []string{"transactions", "list", "--project", "314", "--jq", ".metadata | [.truncated, .limits.hardcap, .counts.total]", "-o", "json"},
			calls: []string{"GET projects/314/transactions"}, json: `[false, null, 99]`,
			check: func(t *testing.T, _ string, _ error, _ []etCall) {
				t.Helper()
				assert.Empty(t, f.stderr.String())
			}},
	})
}

// TestListEnvelopeYAMLKeyOrder pins type, schema_version, metadata, items for
// the error-tracking lists, whose default YAML codec would sort the keys.
func TestListEnvelopeYAMLKeyOrder(t *testing.T) {
	f := newFakeET(t)
	f.reply("GET projects/314/errors", 200, `{"errors":[{"id":1}]}`)
	f.reply("GET projects/314/users", 200, `{"users":[{"uid":"u1","name":"A","login":"a"}]}`)
	for name, args := range map[string][]string{
		"errors list": {"errors", "list", "--project", "314", "-o", "yaml"},
		"users list":  {"users", "list", "--project", "314", "-o", "yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := f.run(args...)
			require.NoError(t, err)
			last := -1
			for _, key := range []string{"\ntype: ", "\nschema_version: ", "\nmetadata:", "\nitems:"} {
				idx := strings.Index("\n"+out, key)
				require.Greater(t, idx, last, "key %q out of order in:\n%s", key, out)
				last = idx
			}
		})
	}
}

// TestUsersListHintMatchesNext: with a known total the hint must not say
// "see all", because next asks for a larger page, not for every user.
func TestUsersListHintMatchesNext(t *testing.T) {
	f := newFakeET(t)
	const route = "GET projects/314/users"
	users := func(n int) string {
		return strings.TrimSuffix(strings.Repeat(`{"uid":"u","name":"A","login":"a"},`, n), ",")
	}
	f.runCases(t, []cliCase{
		{name: "a known total over the next page", setup: func(f *fakeET) {
			withArgv(f.t, "gcx", "error-tracking", "users", "list", "--project", "314", "--limit", "60")
			f.reply(route, 200, `{"users":[`+users(61)+`],"totalCount":250}`)
		}, args: []string{"users", "list", "--project", "314", "--limit", "60", "-o", "json"}, calls: []string{route},
			stderr: "hint: showing first 60 of 250 users; narrow with --search or see more: gcx error-tracking users list --project 314 --limit 100",
			check: func(t *testing.T, _ string, _ error, _ []etCall) {
				t.Helper()
				assert.NotContains(t, f.stderr.String(), "see all")
			}},
	})
}

// TestUsersListTotalIsOnlyTheServersTotalCount: counts.total comes from the
// API's totalCount on a truncated page and is null when the API sends none.
func TestUsersListTotalIsOnlyTheServersTotalCount(t *testing.T) {
	f := newFakeET(t)
	const route = "GET projects/314/users"
	users := func(n int) string {
		return strings.TrimSuffix(strings.Repeat(`{"uid":"u","name":"A","login":"a"},`, n), ",")
	}
	pick := []string{"--jq", ".metadata | [.truncated, .counts.returned, .counts.total, .limits.requested, .limits.hardcap]", "-o", "json"}
	f.runCases(t, []cliCase{
		{name: "a total above the page is reported", setup: func(f *fakeET) {
			f.reply(route, 200, `{"users":[`+users(3)+`],"totalCount":7}`)
		}, args: append([]string{"users", "list", "--project", "314", "--limit", "2"}, pick...), calls: []string{route}, json: `[true, 2, 7, 2, null]`},
		{name: "a total that does not exceed the page is dropped, not guessed", setup: func(f *fakeET) {
			f.reply(route, 200, `{"users":[`+users(3)+`],"totalCount":2}`)
		}, args: append([]string{"users", "list", "--project", "314", "--limit", "2"}, pick...), calls: []string{route}, json: `[true, 2, null, 2, null]`},
		{name: "a complete page's total is what was returned", setup: func(f *fakeET) {
			f.reply(route, 200, `{"users":[`+users(2)+`],"totalCount":2}`)
		}, args: append([]string{"users", "list", "--project", "314", "--limit", "5"}, pick...), calls: []string{route}, json: `[false, 2, 2, 5, null]`},
	})
}
