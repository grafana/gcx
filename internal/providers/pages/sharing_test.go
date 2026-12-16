package pages //nolint:testpackage // Verify sharing plans on unexported options.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var sharingNow = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) //nolint:gochecknoglobals // Fixed clock shared by the sharing tests.

// fakeUsers is an organization's logins and user IDs.
type fakeUsers struct {
	ids     map[string]int64
	lookups []string
}

func (f *fakeUsers) FindUser(_ context.Context, login string) (clientpages.Share, error) {
	f.lookups = append(f.lookups, login)
	id, ok := f.ids[login]
	if !ok {
		return clientpages.Share{}, fmt.Errorf("no user with the login %s in this organization", login)
	}
	return clientpages.Share{UserID: id, Login: login}, nil
}

// unlistedPage is an unlisted page as its author reads it: the catalog
// sends only the author its source and who it's shared with.
func unlistedPage() *clientpages.Entry {
	return &clientpages.Entry{ID: "pub-1", Title: "Q3 review", Unlisted: true, SourcePageID: "draft-1", SharedWith: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}}
}

// othersView is an unlisted page as anyone but its author reads it, with
// role their own role on it, if any.
func othersView(role string) *clientpages.Entry {
	page := unlistedPage()
	page.SourcePageID, page.SharedWith, page.SharedRole = "", nil, role
	return page
}

func sharingOpts(set func(*sharingUpdateOpts)) *sharingUpdateOpts {
	opts := bound(&sharingUpdateOpts{clock: func() time.Time { return sharingNow }}, set)
	return opts
}

func at(value string) *time.Time {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return &t
}

func TestSharingUpdateValidation(t *testing.T) {
	for name, tt := range map[string]struct {
		set  func(*sharingUpdateOpts)
		want string
	}{
		"nothing to change":        {func(*sharingUpdateOpts) {}, "nothing to change"},
		"unknown role":             {func(o *sharingUpdateOpts) { o.AddUsers, o.Role = []string{"ben"}, "owner" }, "--role must be"},
		"role without people":      {func(o *sharingUpdateOpts) { o.Role, o.LinkSharingSet, o.LinkSharing = "editor", true, true }, "--role applies to --add-user"},
		"add and remove":           {func(o *sharingUpdateOpts) { o.AddUsers, o.RemoveUsers = []string{"ben"}, []string{"Ben"} }, "both --add-user and --remove-user"},
		"expiry with the link off": {func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkExpires = true, "2027-01-31" }, "--link-expires needs link sharing"},
		"expiry that passed":       {func(o *sharingUpdateOpts) { o.LinkExpires = "2026-12-01" }, "has passed"},
		"expiry too far":           {func(o *sharingUpdateOpts) { o.LinkExpires = "2028-01-01" }, "more than 365 days"},
		"expiry not a date":        {func(o *sharingUpdateOpts) { o.LinkExpires = "next week" }, "must be never, a date"},
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorContains(t, sharingOpts(tt.set).Validate(), tt.want)
		})
	}
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkSharing, o.LinkExpires = true, true, "2027-01-31" })
	require.NoError(t, opts.Validate())
	assert.Equal(t, at("2027-01-31T00:00:00Z"), opts.expires, "a date is the start of that day in UTC")
	require.NoError(t, sharingOpts(func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkExpires = true, "never" }).Validate(), "never needs no link")
}

func TestSharingPlanKeepsWhatTheFlagsLeaveOut(t *testing.T) {
	page := unlistedPage()
	page.LinkSharing, page.LinkExpiresAt = true, at("2027-02-01T00:00:00Z")
	users := &fakeUsers{ids: map[string]int64{"ben": 9}}
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.AddUsers = []string{"ben"} })
	require.NoError(t, opts.Validate())

	change, err := opts.plan(context.Background(), page, users)
	require.NoError(t, err)
	assert.Equal(t, clientpages.Sharing{
		Users:         []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}, {UserID: 9, Login: "ben", Role: clientpages.RoleViewer}},
		LinkSharing:   true,
		LinkExpiresAt: at("2027-02-01T00:00:00Z"),
	}, change.send, "the whole list goes, with the link as it was")
	assert.Equal(t, []string{"ben"}, change.Added)
	assert.True(t, change.changed())
}

func TestSharingPlan(t *testing.T) {
	for name, tt := range map[string]struct {
		page    func(*clientpages.Entry)
		set     func(*sharingUpdateOpts)
		want    clientpages.Sharing
		lookups []string
		roles   []string
		changed bool
	}{
		"remove a person": {
			set:     func(o *sharingUpdateOpts) { o.RemoveUsers = []string{"ANA"} },
			want:    clientpages.Sharing{Users: []clientpages.Share{}},
			changed: true,
		},
		"promote someone already shared without a lookup": {
			page:    func(p *clientpages.Entry) { p.SharedWith[0].Role = clientpages.RoleViewer },
			set:     func(o *sharingUpdateOpts) { o.AddUsers, o.Role = []string{"ana"}, clientpages.RoleEditor },
			want:    clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}},
			roles:   []string{"ana"},
			changed: true,
		},
		"the role a viewer with no stored role already has changes nothing": {
			page: func(p *clientpages.Entry) { p.SharedWith[0].Role = "" },
			set:  func(o *sharingUpdateOpts) { o.AddUsers, o.Role = []string{"ana"}, clientpages.RoleViewer },
			want: clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana"}}},
		},
		"adding someone already shared changes nothing": {
			set:  func(o *sharingUpdateOpts) { o.AddUsers = []string{"ana"} },
			want: clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}},
		},
		"turn the link on until a date": {
			set: func(o *sharingUpdateOpts) {
				o.LinkSharingSet, o.LinkSharing, o.LinkExpires = true, true, "2027-01-31T17:00:00Z"
			},
			want:    clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}, LinkSharing: true, LinkExpiresAt: at("2027-01-31T17:00:00Z")},
			changed: true,
		},
		"never clears the expiry": {
			page:    func(p *clientpages.Entry) { p.LinkSharing, p.LinkExpiresAt = true, at("2027-01-31T17:00:00Z") },
			set:     func(o *sharingUpdateOpts) { o.LinkExpires = "never" },
			want:    clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}, LinkSharing: true},
			changed: true,
		},
		"turning the link off drops its expiry": {
			page:    func(p *clientpages.Entry) { p.LinkSharing, p.LinkExpiresAt = true, at("2027-01-31T17:00:00Z") },
			set:     func(o *sharingUpdateOpts) { o.LinkSharingSet = true },
			want:    clientpages.Sharing{Users: []clientpages.Share{{UserID: 7, Login: "ana", Role: clientpages.RoleEditor}}},
			changed: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			page := unlistedPage()
			if tt.page != nil {
				tt.page(page)
			}
			users := &fakeUsers{}
			opts := sharingOpts(tt.set)
			require.NoError(t, opts.Validate())
			change, err := opts.plan(context.Background(), page, users)
			require.NoError(t, err)
			assert.Equal(t, tt.want, change.send)
			assert.Equal(t, tt.lookups, users.lookups)
			assert.Equal(t, append([]string{}, tt.roles...), change.RoleChanged)
			assert.Empty(t, change.Added, "nobody new is shared with")
			assert.Equal(t, tt.changed, change.changed())
		})
	}
}

func TestSharingPlanRefusals(t *testing.T) {
	folderPage := &clientpages.Entry{ID: "pub-2", Title: "Ops", FolderUID: "ops"}
	for name, tt := range map[string]struct {
		page *clientpages.Entry
		set  func(*sharingUpdateOpts)
		want string
	}{
		"a page in a folder":          {folderPage, func(o *sharingUpdateOpts) { o.AddUsers = []string{"ben"} }, "folder's permissions"},
		"removing someone not shared": {unlistedPage(), func(o *sharingUpdateOpts) { o.RemoveUsers = []string{"ben"} }, "isn't shared with ben"},
		"an unknown login":            {unlistedPage(), func(o *sharingUpdateOpts) { o.AddUsers = []string{"zoe"} }, "no user with the login zoe"},
		"an expiry with the link off": {unlistedPage(), func(o *sharingUpdateOpts) { o.LinkExpires = "2027-01-31" }, "link sharing, which is off"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := sharingOpts(tt.set)
			require.NoError(t, opts.Validate())
			_, err := opts.plan(context.Background(), tt.page, &fakeUsers{ids: map[string]int64{"ben": 9}})
			require.ErrorContains(t, err, tt.want)
		})
	}

	crowded := unlistedPage()
	for i := range clientpages.MaxShares - 1 {
		crowded.SharedWith = append(crowded.SharedWith, clientpages.Share{UserID: int64(100 + i), Login: fmt.Sprintf("user%d", i)})
	}
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.AddUsers = []string{"ben"} })
	require.NoError(t, opts.Validate())
	_, err := opts.plan(context.Background(), crowded, &fakeUsers{ids: map[string]int64{"ben": 9}})
	require.ErrorContains(t, err, "at most 50 people")
}

func TestOrgUsersMatchesTheLoginExactly(t *testing.T) {
	var queries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/org/users/lookup", r.URL.Path)
		assert.Equal(t, "1000", r.URL.Query().Get("limit"), "a short login can match many people")
		queries = append(queries, r.URL.Query().Get("query"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]map[string]any{{"userId": 8, "login": "anabel"}, {"userId": 7, "login": "Ana"}})
	}))
	t.Cleanup(server.Close)
	users := orgUsers{http: server.Client(), host: server.URL}

	share, err := users.FindUser(context.Background(), "ana")
	require.NoError(t, err)
	assert.Equal(t, clientpages.Share{UserID: 7, Login: "Ana"}, share)

	_, err = users.FindUser(context.Background(), "an")
	require.ErrorContains(t, err, "no user with the login an")
	assert.Equal(t, []string{"ana", "an"}, queries)
}

func TestSharingUpdateResult(t *testing.T) {
	page := unlistedPage()
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkSharing = true, true })
	require.NoError(t, opts.Validate())
	change, err := opts.plan(context.Background(), page, &fakeUsers{})
	require.NoError(t, err)

	dry := newSharingUpdateResult(change, true)
	assert.False(t, *dry.Changed, "a dry run changes nothing")
	var out bytes.Buffer
	require.NoError(t, renderSharingUpdate(&out, dry))
	assert.Contains(t, out.String(), "Dry run, nothing changed")
	assert.Contains(t, out.String(), "Link sharing: on, no expiry")

	data, err := json.Marshal(newSharingUpdateResult(change, false))
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, "updated", decoded["action"])
	assert.Equal(t, true, decoded["changed"])
	assert.Contains(t, decoded, "before")
	assert.Contains(t, decoded, "after")
	assert.NotContains(t, decoded, "dry_run", "a real update is no dry run")

	data, err = json.Marshal(dry)
	require.NoError(t, err)
	decoded = map[string]any{}
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.Equal(t, true, decoded["dry_run"], "the shared mutation field")
	assert.NotContains(t, decoded, "dryRun")
}

func TestSharingUpdateRefusesEmptyValues(t *testing.T) {
	for name, tt := range map[string]struct {
		args []string
		want string
	}{
		"empty expiry":          {[]string{"--link-sharing", "--link-expires", ""}, "--link-expires needs a value"},
		"blank expiry":          {[]string{"--link-sharing", "--link-expires", " "}, "--link-expires needs a value"},
		"empty login to add":    {[]string{"--link-sharing", "--add-user", ""}, "--add-user needs a Grafana login"},
		"empty login to remove": {[]string{"--link-sharing", "--remove-user", ""}, "--remove-user needs a Grafana login"},
		"trailing comma":        {[]string{"--add-user", "ana,"}, "--add-user has an empty login"},
		"blank login":           {[]string{"--add-user", " "}, "--add-user has an empty login"},
		"empty role":            {[]string{"--add-user", "ana", "--role", ""}, "--role needs a value"},
	} {
		t.Run(name, func(t *testing.T) {
			opts := sharingOpts(func(o *sharingUpdateOpts) { require.NoError(t, o.flags.Parse(tt.args)) })
			opts.LinkSharingSet = opts.flags.Changed("link-sharing")
			require.ErrorContains(t, opts.Validate(), tt.want)
		})
	}
	opts := sharingOpts(func(o *sharingUpdateOpts) { require.NoError(t, o.flags.Parse([]string{"--add-user", " ana , ben"})) })
	require.NoError(t, opts.Validate())
	assert.Equal(t, []string{"ana", "ben"}, opts.AddUsers, "logins are trimmed")
}

func TestSharingPlanRemovesADuplicateLoginOnce(t *testing.T) {
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.RemoveUsers = []string{"ana", "ANA"} })
	require.NoError(t, opts.Validate())
	change, err := opts.plan(context.Background(), unlistedPage(), &fakeUsers{})
	require.NoError(t, err)
	assert.Equal(t, []string{"ana"}, change.Removed)
}

func TestRenderSharing(t *testing.T) {
	for name, tt := range map[string]struct {
		entry *clientpages.Entry
		want  []string
	}{
		"folder": {&clientpages.Entry{Title: "Ops", FolderUID: "ops"}, []string{"Ops is in folder ops"}},
		"unlisted": {func() *clientpages.Entry {
			p := unlistedPage()
			p.LinkSharing, p.LinkExpiresAt = true, at("2027-01-31T17:00:00Z")
			return p
		}(), []string{"Q3 review is unlisted.", "until 2027-01-31T17:00:00Z", "ana (editor)"}},
		"no one": {&clientpages.Entry{Title: "Draft", Unlisted: true, SourcePageID: "draft-1"}, []string{"Link sharing: off", "Shared with: no one"}},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, renderSharing(&out, newSharingResult(tt.entry)))
			for _, want := range tt.want {
				assert.Contains(t, out.String(), want)
			}
			assert.NotContains(t, out.String(), "<nil>")
		})
	}
}

func TestOrgUsersSaysWhenTheLookupIsFull(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		users := make([]map[string]any, lookupLimit)
		for i := range users {
			users[i] = map[string]any{"userId": i + 100, "login": fmt.Sprintf("diana%d", i)}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(users)
	}))
	t.Cleanup(server.Close)

	_, err := orgUsers{http: server.Client(), host: server.URL}.FindUser(context.Background(), "ana")
	require.ErrorContains(t, err, "matches more than 1000 people")
}

func TestSharingIsTheAuthorsToSee(t *testing.T) {
	page := othersView(clientpages.RoleViewer)
	result := newSharingResult(page)

	data, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.NotContains(t, decoded, "sharedWith", "the list isn't empty, only hidden from this caller")
	assert.Equal(t, "viewer", decoded["sharedRole"])
	var out bytes.Buffer
	require.NoError(t, renderSharing(&out, result))
	assert.Contains(t, out.String(), "only the page's author can see who; it's shared with you as viewer")
	assert.NotContains(t, out.String(), "no one")

	_, err = sharingOpts(func(o *sharingUpdateOpts) { o.RemoveUsers = []string{"ana"} }).plan(context.Background(), page, &fakeUsers{})
	require.ErrorContains(t, err, "only the author of Q3 review can see or change who it's shared with", "not that the page isn't shared with ana")

	unshared := unlistedPage()
	unshared.SharedWith = nil
	data, err = json.Marshal(newSharingResult(unshared))
	require.NoError(t, err)
	assert.Contains(t, string(data), `"sharedWith":[]`, "the author sees an empty list as empty")
}

// TestSharingIsHiddenFromSomeoneNotSharedWith covers a caller who gets
// neither who the page is shared with nor a role of their own, such as a
// colleague who opens it by its link, or a service account.
func TestSharingIsHiddenFromSomeoneNotSharedWith(t *testing.T) {
	page := othersView("")
	result := newSharingResult(page)

	data, err := json.Marshal(result)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(data, &decoded))
	assert.NotContains(t, decoded, "sharedWith", "an empty list would read as shared with no one")
	assert.NotContains(t, decoded, "sharedRole")
	var out bytes.Buffer
	require.NoError(t, renderSharing(&out, result))
	assert.Contains(t, out.String(), "Shared with: only the page's author can see who\n")
	assert.NotContains(t, out.String(), "no one")

	for name, set := range map[string]func(*sharingUpdateOpts){
		"remove":       func(o *sharingUpdateOpts) { o.RemoveUsers = []string{"ana"} },
		"add":          func(o *sharingUpdateOpts) { o.AddUsers = []string{"ben"} },
		"link sharing": func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkSharing = true, true },
	} {
		t.Run(name, func(t *testing.T) {
			users := &fakeUsers{ids: map[string]int64{"ben": 9}}
			opts := sharingOpts(set)
			require.NoError(t, opts.Validate())
			_, err := opts.plan(context.Background(), page, users)
			require.EqualError(t, err, "only the author of Q3 review can see or change who it's shared with")
			assert.Empty(t, users.lookups, "refused before looking anyone up")
		})
	}
}

func TestSharingPlanLeavesAnExpiredLinkAlone(t *testing.T) {
	page := unlistedPage()
	page.LinkExpiresAt = at("2026-11-01T00:00:00Z") // expired, so the catalog reports the link off
	opts := sharingOpts(func(o *sharingUpdateOpts) { o.AddUsers = []string{"ana"} })
	require.NoError(t, opts.Validate())
	change, err := opts.plan(context.Background(), page, &fakeUsers{})
	require.NoError(t, err)
	assert.False(t, change.changed(), "nothing to send for someone already shared")

	opts = sharingOpts(func(o *sharingUpdateOpts) { o.LinkSharingSet, o.LinkSharing = true, true })
	require.NoError(t, opts.Validate())
	change, err = opts.plan(context.Background(), page, &fakeUsers{})
	require.NoError(t, err)
	assert.True(t, change.send.LinkSharing)
	assert.Nil(t, change.send.LinkExpiresAt, "turning the link back on doesn't resend the expiry that passed")
	assert.Nil(t, change.After.LinkExpiresAt)
}

// runSharingUpdate runs sharing update against a fake stack whose catalog
// answers with page, and returns the requests sent and the JSON result.
func runSharingUpdate(t *testing.T, page func(method string) *clientpages.Entry, args ...string) ([]string, map[string]any) {
	t.Helper()
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/plugins/") {
			http.NotFound(w, r) // loading a context probes the server first
			return
		}
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"page": page(r.Method)}}))
	}))
	t.Cleanup(server.Close)
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgFile, []byte(`
version: 1
stacks:
  dev:
    grafana:
      server: `+server.URL+`
      token: dev-token
      org-id: 1
contexts:
  dev:
    stack: dev
current-context: dev
`), 0o600))

	cmd := Commands()
	var out bytes.Buffer
	cmd.SetArgs(append([]string{"catalog", "sharing", "update", "pub-1", "-o", "json", "--config", cfgFile}, args...))
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	require.NoError(t, cmd.Execute())
	var result map[string]any
	require.NoError(t, json.Unmarshal(out.Bytes(), &result))
	return requests, result
}

func TestSharingUpdateDryRunSendsNothing(t *testing.T) {
	requests, result := runSharingUpdate(t, func(string) *clientpages.Entry { return unlistedPage() }, "--link-sharing", "--dry-run")
	assert.Equal(t, []string{"GET /api/plugins/grafana-assistant-app/resources/api/v1/page-catalog/pub-1"}, requests, "a dry run reads the page and sends no PUT")
	assert.Equal(t, true, result["dry_run"])
	assert.Equal(t, false, result["changed"])
}

func TestSharingUpdateShowsTheAuthorThePageItShared(t *testing.T) {
	requests, result := runSharingUpdate(t, func(method string) *clientpages.Entry {
		page := unlistedPage()
		if method == http.MethodPut {
			page.LinkSharing, page.SourcePageID = true, "" // a response without the page's source
		}
		return page
	}, "--link-sharing")
	assert.Equal(t, []string{"GET /api/plugins/grafana-assistant-app/resources/api/v1/page-catalog/pub-1", "PUT /api/plugins/grafana-assistant-app/resources/api/v1/page-catalog/pub-1/sharing"}, requests)
	assert.Equal(t, true, result["changed"])
	after, ok := result["after"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, true, after["linkSharing"])
	assert.Equal(t, []any{map[string]any{"userId": float64(7), "login": "ana", "role": "editor"}}, after["sharedWith"], "only the author can share, so the list stays theirs to see")
}
