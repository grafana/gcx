package pages //nolint:testpackage // Verify flag validation and publish audience rules on unexported options.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	clientpages "github.com/grafana/gcx/internal/assistant/pages"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bound returns opts after binding its flags, as the command does, then
// applying set.
func bound[T interface{ setup(flags *pflag.FlagSet) }](opts T, set func(T)) T {
	opts.setup(pflag.NewFlagSet("test", pflag.ContinueOnError))
	set(opts)
	return opts
}

func TestPublicationOfANewPage(t *testing.T) {
	link := &clientpages.Link{Title: "Checkout health"}
	for name, tt := range map[string]struct {
		opts    publishOpts
		meta    clientpages.Metadata
		sharing *clientpages.Sharing
		err     string
	}{
		"folder": {
			opts: publishOpts{Folder: "ops", Category: "report"},
			meta: clientpages.Metadata{Title: "Checkout health", Category: "report", FolderUID: "ops"},
		},
		"unlisted with its link shared": {
			opts:    publishOpts{Unlisted: true, LinkSharing: true, Title: "Checkout"},
			meta:    clientpages.Metadata{Title: "Checkout", Category: "other", Unlisted: true},
			sharing: &clientpages.Sharing{Users: []clientpages.Share{}, LinkSharing: true},
		},
		"no audience": {err: "a new page needs --folder"},
	} {
		t.Run(name, func(t *testing.T) {
			meta, sharing, err := tt.opts.publication(link)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.meta, meta)
			assert.Equal(t, tt.sharing, sharing)
		})
	}
}

func TestPublicationOfAPublishedPageKeepsItsAudience(t *testing.T) {
	link := &clientpages.Link{Publication: &clientpages.Publication{ID: "pub-1", Version: 3}}
	meta, sharing, err := (&publishOpts{Description: "New"}).publication(link)
	require.NoError(t, err)
	assert.Equal(t, clientpages.Metadata{Description: "New"}, meta)
	assert.Nil(t, sharing)

	_, _, err = (&publishOpts{Folder: "elsewhere"}).publication(link)
	require.ErrorContains(t, err, "already published")
}

func TestPublishFlagValidation(t *testing.T) {
	for name, tt := range map[string]struct {
		opts publishOpts
		err  string
	}{
		"folder and unlisted":     {publishOpts{Folder: "ops", Unlisted: true}, "mutually exclusive"},
		"link sharing alone":      {publishOpts{LinkSharing: true}, "requires --unlisted"},
		"unknown category":        {publishOpts{Category: "dashboard"}, "--category must be one of"},
		"too many tags":           {publishOpts{Tags: make([]string, 13)}, "at most 12"},
		"long description":        {publishOpts{Description: strings.Repeat("x", 2001)}, "--description"},
		"valid unlisted with tag": {publishOpts{Unlisted: true, LinkSharing: true, Tags: []string{"checkout"}}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			opts := bound(&publishOpts{}, func(o *publishOpts) {
				o.Folder, o.Unlisted, o.LinkSharing, o.Category, o.Tags, o.Description = tt.opts.Folder, tt.opts.Unlisted, tt.opts.LinkSharing, tt.opts.Category, tt.opts.Tags, tt.opts.Description
			})
			err := opts.Validate()
			if tt.err == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestSnapshotFailureLeadsWithTheStacksReason(t *testing.T) {
	refusal := func(status int, message string) error {
		body, err := json.Marshal(map[string]any{"name": "BAD_REQUEST", "message": message, "traceId": "abc"})
		require.NoError(t, err)
		return fmt.Errorf("capture page: %w", &gcxerrors.HTTPStatusError{Status: status, ServerMessage: string(body)})
	}
	for _, test := range []struct {
		status          int
		message, want   string
		details, advice string
	}{
		{400, "Server page capture failed: the renderer stopped after 60 s, before the page finished or showed a failure card.", "The page could not be captured", "the renderer stopped after 60 s", "MutationObserver"},
		{400, "Server page capture failed: HTTP 502. Check page startup, datasource queries and capture selectors. Opening the canvas is not required.", "The page could not be captured", "Check page startup, datasource queries and capture selectors.", "--click and --scroll-to"},
		{409, "The latest page build failed: src/App.tsx(1,1): error TS1005. Fix it and rebuild before taking a screenshot.", "The draft's latest build failed", "error TS1005", "push"},
		{409, "This page has no built version yet. Build it before taking a screenshot.", "The draft has no build yet", "no built version", "Push the page"},
		{409, "The page changed during capture. Retry the screenshot to verify the latest build.", "The page changed during the capture", "changed during capture", "Snapshot again"},
	} {
		var failure gcxerrors.DetailedError
		require.ErrorAs(t, snapshotFailure(refusal(test.status, test.message)), &failure, test.message)
		assert.Equal(t, test.want, failure.Summary)
		assert.Contains(t, failure.Details, test.details)
		shown := failure.Error()
		assert.NotContains(t, shown, "canvas", "gcx users have no canvas")
		assert.NotContains(t, shown, `"name"`, "the raw response isn't printed again")
		assert.Contains(t, shown, fmt.Sprintf("HTTP %d, trace ID abc", test.status), "the trace ID stays for support")
		assert.Contains(t, strings.Join(failure.Suggestions, "\n"), test.advice)
	}

	other := &gcxerrors.HTTPStatusError{Status: 500, ServerMessage: `{"message":"boom"}`}
	assert.Equal(t, error(other), snapshotFailure(other), "only refusals of the capture are reworded")
	plain := &gcxerrors.HTTPStatusError{Status: 400, ServerMessage: "not json"}
	assert.Equal(t, error(plain), snapshotFailure(plain))
}

func TestSnapshotAndListFlagValidation(t *testing.T) {
	require.ErrorContains(t, (&snapshotOpts{Width: 100}).Validate(), "--width")
	require.ErrorContains(t, (&snapshotOpts{Width: 1200, Theme: "blue"}).Validate(), "--theme")
	require.ErrorContains(t, (&snapshotOpts{Width: 1200, Clicks: make([]string, 17)}).Validate(), "--click")
	require.ErrorContains(t, (&snapshotOpts{Width: 1200, Clicks: []string{strings.Repeat("a", 301)}}).Validate(), "at most 300 characters")
	require.ErrorContains(t, (&snapshotOpts{Width: 1200, ScrollTo: strings.Repeat("a", 301)}).Validate(), "at most 300 characters")
	for _, name := range []string{"shots/one", "..", `a\b`} {
		require.ErrorContains(t, (&snapshotOpts{Width: 1200, Name: name}).Validate(), "--name", name)
	}
	require.NoError(t, bound(&snapshotOpts{}, func(o *snapshotOpts) { o.Name = "errors-section" }).Validate())
	require.NoError(t, bound(&snapshotOpts{}, func(o *snapshotOpts) { o.Theme = "light" }).Validate())

	require.ErrorContains(t, (&listOpts{Section: "all", Limit: 30}).Validate(), "--section")
	require.ErrorContains(t, (&listOpts{Limit: -1}).Validate(), "--limit")
	require.NoError(t, bound(&listOpts{}, func(o *listOpts) { o.Section = "mine" }).Validate())
	require.ErrorContains(t, (&listVersionsOpts{Page: "pub-1", Limit: -1}).Validate(), "--limit")
	require.ErrorContains(t, (&listVersionsOpts{Page: " "}).Validate(), "PAGE must be")
	require.NoError(t, bound(&listVersionsOpts{}, func(o *listVersionsOpts) { o.Page, o.Limit = "pub-1", 0 }).Validate())

	require.ErrorContains(t, (&createOpts{Title: "  "}).Validate(), "--title is required")
	require.ErrorContains(t, (&createOpts{Title: "Launch review", Runtime: "vue"}).Validate(), "--runtime must be react or html")
	require.ErrorContains(t, (&createOpts{Title: "Launch review", Style: "Key Note", Runtime: clientpages.RuntimeHTML}).Validate(), "no style pack id")
}

type fakeLister []clientpages.ListBatch

func (f *fakeLister) List(context.Context, clientpages.ListOptions) (*clientpages.ListBatch, error) {
	batch := (*f)[0]
	*f = (*f)[1:]
	return &batch, nil
}

func TestListPagesReportsADegradedCatalogAsPartial(t *testing.T) {
	lister := &fakeLister{
		{Pages: []clientpages.Entry{{ID: "a"}}, NextCursor: "next"},
		{Pages: []clientpages.Entry{{ID: "b"}}, Degraded: true},
	}
	result, err := listPages(context.Background(), lister, &listOpts{Limit: 30}, []string{"gcx", "pages", "list"})
	require.NoError(t, err)
	assert.Len(t, result.Items, 2)
	assert.True(t, result.Degraded)
	assert.Equal(t, "gcx.partial_result", result.Type)
	require.NotNil(t, result.Error)
	assert.Equal(t, gcxerrors.ExitPartialFailure, result.Error.ExitCode)

	complete, err := listPages(context.Background(), &fakeLister{{Pages: []clientpages.Entry{}}}, &listOpts{Limit: 30}, nil)
	require.NoError(t, err)
	assert.Empty(t, complete.Type)
	assert.Nil(t, complete.Error)
	assert.NotNil(t, complete.Items, "an empty list is [] in JSON")
}

func TestInvalidFlagsAreUsageErrors(t *testing.T) {
	for _, args := range [][]string{
		{"drafts", "snapshot", "--width", "100"},
		{"drafts", "serve", "--port", "70000"},
		{"drafts", "serve", "--theme", "blue"},
		{"catalog", "list", "--limit", "-1"},
		{"catalog", "list-versions", "page-1", "--limit", "-1"},
		{"catalog", "list-versions", ""},
		{"catalog", "list-versions", "  "},
		{"drafts", "create", "--title", ""},
		{"drafts", "publish", "--folder", "ops", "--unlisted"},
		{"drafts", "pull", "page-1", "--force"},
		{"catalog", "get", "page-1", "-o", "xml"},
		{"drafts", "speaker-notes", "update"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			cmd := Commands()
			cmd.SetArgs(args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, err, &usage)
		})
	}
}

func TestMutationsUseTheSharedResult(t *testing.T) {
	for name, tt := range map[string]struct {
		result any
		want   string
	}{
		"create": {
			result: newCreateResult(&clientpages.LocalPage{ChatID: "chat-1", PageID: "draft-1", Title: "Checkout health", URL: "https://example.grafana.net/draft", Dir: "checkout-health", Files: 3}),
			want: `{"type":"gcx.mutation","schema_version":"1","action":"created","target":{"kind":"Page","id":"draft-1"},"changed":true,
				"chatId":"chat-1","pageId":"draft-1","title":"Checkout health","url":"https://example.grafana.net/draft","dir":"checkout-health","files":3}`,
		},
		"first push of a pulled page": {
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusBuilt, URL: "https://example.grafana.net/draft", ReleaseID: "rel-2", Written: []string{"src/App.tsx"}, Deleted: []string{}, DraftCreated: true}, "draft-1", "deck"),
			want: `{"type":"gcx.mutation","schema_version":"1","action":"built","target":{"kind":"Page","id":"draft-1"},"changed":true,
				"status":"built","url":"https://example.grafana.net/draft","releaseId":"rel-2","written":["src/App.tsx"],"deleted":[],"draftCreated":true}`,
		},
		"push with nothing to send": {
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusUnchanged, URL: "https://example.grafana.net/draft", Written: []string{}, Deleted: []string{}}, "draft-1", "deck"),
			want: `{"type":"gcx.mutation","schema_version":"1","action":"unchanged","target":{"kind":"Page","id":"draft-1"},"changed":false,
				"status":"unchanged","url":"https://example.grafana.net/draft","written":[],"deleted":[]}`,
		},
		"publish": {
			result: newPublishResult(&clientpages.Entry{ID: "pub-1", Title: "Checkout health", Category: "report", FolderUID: "ops", Version: 4, Published: true, URL: "https://example.grafana.net/pub-1"}),
			want: `{"type":"gcx.mutation","schema_version":"1","action":"published","target":{"kind":"Page","name":"pub-1"},"changed":true,
				"id":"pub-1","title":"Checkout health","description":"","category":"report","tags":null,"folderUid":"ops","revisionId":"","version":4,
				"published":true,"views":0,"updatedAt":"0001-01-01T00:00:00Z","url":"https://example.grafana.net/pub-1"}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(tt.result)
			require.NoError(t, err)
			assert.JSONEq(t, tt.want, string(got))
		})
	}
}

func TestMutationsRenderForPeople(t *testing.T) {
	for name, tt := range map[string]struct {
		render func(io.Writer, any) error
		result any
		want   []string
	}{
		"create": {
			render: renderCreated,
			result: newCreateResult(&clientpages.LocalPage{ChatID: "chat-1", PageID: "draft-1", Title: "Checkout health", URL: "https://example.grafana.net/draft", Dir: "checkout-health", Files: 3}),
			want:   []string{"Checkout health: 3 files in checkout-health", "Draft: https://example.grafana.net/draft"},
		},
		"first push of a pulled page": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusBuilt, URL: "https://example.grafana.net/draft", Written: []string{"src/App.tsx"}, DraftCreated: true}, "draft-1", "deck"),
			want:   []string{"Started a draft from the published page", "Built: 1 file(s) written", "Draft: https://example.grafana.net/draft"},
		},
		"push with design notes": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusBuilt, URL: "https://example.grafana.net/draft", Written: []string{"styles.css"}, DesignNotes: []string{"styles.css dashes the border of .state."}}, "draft-1", "report"),
			want:   []string{"Built: 1 file(s) written", "Design notes on the CSS this push wrote", "- styles.css dashes the border of .state.", "Draft: https://example.grafana.net/draft"},
		},
		"push of a pulled page with no changes": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusUnchanged, URL: "https://example.grafana.net/pub-1", NoDraft: true}, "pub-1", "deck"),
			want:   []string{"Nothing to push: the directory matches the published page", "Published page: https://example.grafana.net/pub-1"},
		},
		"push that ignores a speaker notes file": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusSaved, URL: "https://example.grafana.net/draft", Ignored: []string{"pages.speaker-notes.json"}}, "draft-1", "deck"),
			want:   []string{"Presenter notes aren't pushed; run " + notesCommand("deck", "deck/pages.speaker-notes.json")},
		},
		"push that ignores a speaker notes file in a directory with a space": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusSaved, URL: "https://example.grafana.net/draft", Ignored: []string{"pages.speaker-notes.json"}}, "draft-1", "Q4 review"),
			want:   []string{notesCommand("Q4 review", "Q4 review/pages.speaker-notes.json")},
		},
		"first push to another stack": {
			render: renderPush,
			result: newPushResult(&clientpages.PushResult{Status: clientpages.StatusBuilt, URL: "https://staging.grafana.net/draft", Written: []string{"src/App.tsx"}, DraftCreated: true, Copied: true}, "draft-1", "Q4 review"),
			want:   []string{"Copied the page to this stack as a new draft", cmdio.ShellCommand([]string{"gcx", "pages", "drafts", "speaker-notes", "update", "--dir", "Q4 review", "--from-context", "SOURCE_CONTEXT"}) + ",", "Draft: https://staging.grafana.net/draft"},
		},
		"first push to another stack with --context": {
			render: renderPush,
			result: func() pushResult {
				r := newPushResult(&clientpages.PushResult{Status: clientpages.StatusBuilt, URL: "https://staging.grafana.net/draft", DraftCreated: true, Copied: true}, "draft-1", "deck")
				r.context = "staging"
				return r
			}(),
			want: []string{cmdio.ShellCommand([]string{"gcx", "pages", "drafts", "speaker-notes", "update", "--dir", "deck", "--from-context", "SOURCE_CONTEXT", "--context", "staging"})},
		},
		"publish": {
			render: renderPublished,
			result: newPublishResult(&clientpages.Entry{ID: "pub-1", Title: "Checkout health", Version: 4, URL: "https://example.grafana.net/pub-1"}),
			want:   []string{"Published Checkout health as version 4.", "https://example.grafana.net/pub-1"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var out bytes.Buffer
			require.NoError(t, tt.render(&out, tt.result))
			for _, want := range tt.want {
				assert.Contains(t, out.String(), want)
			}
		})
	}
}

// notesCommand is the command the hint should print; its quoting depends on
// the OS, so build it with the CLI's own shell quoting.
func notesCommand(dir, file string) string {
	return cmdio.ShellCommand([]string{"gcx", "pages", "drafts", "speaker-notes", "update", "--dir", dir, "--file", file})
}

func TestPullValidatesForceAgainstPage(t *testing.T) {
	opts := bound(&pullOpts{}, func(o *pullOpts) { o.Force = true })
	require.ErrorContains(t, opts.Validate(true), "--force applies only when refreshing")
	require.NoError(t, opts.Validate(false))
}

func TestPullSaysWhenItWroteTheTextSourceOnly(t *testing.T) {
	local := &clientpages.LocalPage{Title: "Checkout health", Dir: "checkout-health", Files: 3, Omitted: []string{"assets/logo.png"}}
	var whole bytes.Buffer
	require.NoError(t, renderLocalPage(&whole, local))
	assert.NotContains(t, whole.String(), "text source only")

	local.TextOnly = true
	var text bytes.Buffer
	require.NoError(t, renderLocalPage(&text, local))
	assert.Contains(t, text.String(), "Left out 1 file(s): assets/logo.png")
	assert.Contains(t, text.String(), "its stylesheets and the SDK under packages/ stay on the stack")
}

func TestPlanNotes(t *testing.T) {
	current := map[string]string{"intro": "Welcome", "demo": "Show it", "old": "Remove me", "blank": ""}
	file := map[string]string{"intro": "Welcome", "demo": "Show the graph", "outro": "Thanks", "gone": "", "blank": ""}

	change := planNotes(current, file, false)
	assert.Equal(t, []string{"demo", "outro"}, change.Set)
	assert.Equal(t, []string{}, change.Cleared, "a slide left out keeps its notes, and clearing an empty note changes nothing")
	assert.Equal(t, []string{"blank", "gone", "intro"}, change.Unchanged)
	assert.Equal(t, map[string]string{"demo": "Show the graph", "outro": "Thanks"}, change.send)

	file["intro"] = ""
	pruned := planNotes(current, file, true)
	assert.Equal(t, []string{"demo", "outro"}, pruned.Set)
	assert.Equal(t, []string{"intro", "old"}, pruned.Cleared, "intro is cleared by the file, old by --prune")
	assert.Equal(t, map[string]string{"demo": "Show the graph", "outro": "Thanks", "intro": "", "old": ""}, pruned.send)
}

func TestNotesUpdateUsesTheSharedResult(t *testing.T) {
	result := newNotesUpdateResult("draft-1", planNotes(map[string]string{"a": "1"}, map[string]string{"a": "1", "b": "2"}, false))
	got, err := json.Marshal(result)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"gcx.mutation","schema_version":"1","action":"updated","target":{"kind":"Page","id":"draft-1"},"changed":true,
		"set":["b"],"cleared":[],"unchanged":["a"]}`, string(got))

	unchanged := newNotesUpdateResult("draft-1", planNotes(map[string]string{"a": "1"}, map[string]string{"a": "1"}, false))
	var out bytes.Buffer
	require.NoError(t, renderNotesUpdate(&out, unchanged))
	assert.Contains(t, out.String(), "Nothing to change")
	require.NoError(t, renderNotesUpdate(&out, result))
	assert.Contains(t, out.String(), "1 set, 0 cleared, 1 unchanged")
}

func TestReadNotesFile(t *testing.T) {
	notes, err := readNotesFile("-", strings.NewReader(`{"intro":"Welcome"}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"intro": "Welcome"}, notes)

	_, err = readNotesFile("-", strings.NewReader(`["intro"]`))
	require.ErrorContains(t, err, "must be a JSON object")
	_, err = readNotesFile("-", strings.NewReader(`{"intro":3}`))
	require.ErrorContains(t, err, "must be a JSON object")
	_, err = readNotesFile("-", strings.NewReader(`null`))
	require.ErrorContains(t, err, "is null")
	_, err = readNotesFile("-", strings.NewReader(`{"intro":null}`))
	require.ErrorContains(t, err, `slide "intro" is null`)
	empty, err := readNotesFile("-", strings.NewReader(`{}`))
	require.NoError(t, err)
	assert.Empty(t, empty)
	_, err = readNotesFile("-", strings.NewReader(`{"bad id":"x"}`))
	require.ErrorContains(t, err, "slide ID")
	_, err = readNotesFile(filepath.Join(t.TempDir(), "missing.json"), nil)
	require.Error(t, err)
}

func TestRenderNotes(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, renderNotes(&out, notesResult{Notes: map[string]string{"b": "Two\n", "a": "One"}}))
	assert.Equal(t, "Speaker notes for 2 slide(s):\n\n[a]\nOne\n\n[b]\nTwo\n", out.String())
	out.Reset()
	require.NoError(t, renderNotes(&out, notesResult{}))
	assert.Equal(t, "No speaker notes.\n", out.String())
}

func TestNotesCommandsNeedADraft(t *testing.T) {
	dir := t.TempDir()
	link, err := json.Marshal(clientpages.Link{Grafana: "https://example.grafana.net", Title: "Q3", Files: map[string]string{}, Publication: &clientpages.Publication{ID: "pub-1", Version: 1}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, clientpages.LinkFile), link, 0o600))
	_, err = draftLink(clientpages.NewClient(nil, "https://example.grafana.net"), dir)
	require.ErrorContains(t, err, "has no draft on https://example.grafana.net yet")
}

func TestNotesUpdateRefusesNullsBeforeAnyRequest(t *testing.T) {
	for _, content := range []string{`null`, `{"intro":null}`} {
		for _, prune := range []bool{false, true} {
			dir := t.TempDir()
			file := filepath.Join(dir, "notes.json")
			require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
			args := []string{"drafts", "speaker-notes", "update", "--dir", dir, "--file", file}
			if prune {
				args = append(args, "--prune")
			}
			cmd := Commands()
			cmd.SetArgs(args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			// The directory has no link and the context no stack: the command
			// must fail on the file before it reads either.
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, cmd.Execute(), &usage, "%s prune=%v", content, prune)
		}
	}
}

func TestSendNotesClearsBeforeItSetsAndKeepsEachRequestWithinTheCap(t *testing.T) {
	send := map[string]string{}
	for i := 1; i <= 200; i++ {
		send[fmt.Sprintf("z%03d", i)] = ""
		send[fmt.Sprintf("a%03d", i)] = "new"
	}
	var requests []map[string]string
	require.NoError(t, sendNotes(context.Background(), func(_ context.Context, part map[string]string) error {
		requests = append(requests, part)
		return nil
	}, send))
	require.Len(t, requests, 2)
	for id, text := range requests[0] {
		assert.Empty(t, text, "the first request only clears: %s", id)
		assert.Equal(t, byte('z'), id[0])
	}
	assert.Len(t, requests[0], clientpages.MaxNoteSlides)
	for id, text := range requests[1] {
		assert.Equal(t, "new", text)
		assert.Equal(t, byte('a'), id[0])
	}
	assert.Len(t, requests[1], clientpages.MaxNoteSlides)
}

func TestSendNotesSendsNothingWithoutChanges(t *testing.T) {
	require.NoError(t, sendNotes(context.Background(), func(context.Context, map[string]string) error {
		t.Fatal("no request expected")
		return nil
	}, map[string]string{}))
}

func TestSendNotesReportsWhatLandedBeforeAFailure(t *testing.T) {
	send := map[string]string{}
	for i := 1; i <= 200; i++ {
		send[fmt.Sprintf("z%03d", i)] = ""
	}
	send["intro"] = "Welcome"
	calls := 0
	err := sendNotes(context.Background(), func(context.Context, map[string]string) error {
		calls++
		if calls == 2 {
			return errors.New("503 unavailable")
		}
		return nil
	}, send)
	require.ErrorContains(t, err, "partial write: 200 of 201 slides were written")
	require.ErrorContains(t, err, "z001, z002")
	require.ErrorContains(t, err, "503 unavailable")

	// A first request that fails reports the bare error: nothing landed.
	err = sendNotes(context.Background(), func(context.Context, map[string]string) error { return errors.New("boom") }, send)
	require.EqualError(t, err, "boom")
}

func TestListSaysWhatTheDefaultSectionCovers(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, renderList(&out, listResult{Items: []clientpages.Entry{}}))
	assert.Contains(t, out.String(), "try --section mine")

	out.Reset()
	require.NoError(t, renderList(&out, listResult{Section: "mine", Items: []clientpages.Entry{}}))
	assert.NotContains(t, out.String(), "try --section mine")
}

func TestRenderContentShowsWhenTheSharedLinkExpires(t *testing.T) {
	expires := time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)
	var out bytes.Buffer
	require.NoError(t, renderContent(&out, &clientpages.Content{Page: clientpages.Entry{Title: "Checkout health", LinkExpiresAt: &expires}}))
	assert.Contains(t, out.String(), "Shared link expires:")

	out.Reset()
	require.NoError(t, renderContent(&out, &clientpages.Content{Page: clientpages.Entry{Title: "Checkout health"}}))
	assert.NotContains(t, out.String(), "expires")
}

func TestNoDraftPushDoesNotSuggestSpeakerNotesUpdate(t *testing.T) {
	var out bytes.Buffer
	result := newPushResult(&clientpages.PushResult{Status: clientpages.StatusUnchanged, URL: "https://example.grafana.net/pub-1", NoDraft: true, Ignored: []string{"pages.speaker-notes.json"}}, "pub-1", "deck")
	require.NoError(t, renderPush(&out, result))
	assert.Contains(t, out.String(), "pages.speaker-notes.json")
	assert.NotContains(t, out.String(), "speaker-notes update", "with no draft the command would fail")
}

// fakeHistory serves batches of a page's history by their before cursor.
type fakeHistory struct {
	batches map[int]clientpages.HistoryBatch
	befores []int
}

func (f *fakeHistory) History(_ context.Context, _ string, before int) (*clientpages.HistoryBatch, error) {
	f.befores = append(f.befores, before)
	batch := f.batches[before]
	return &batch, nil
}

func versions(from, to int) []clientpages.Version {
	var out []clientpages.Version
	for v := from; v >= to; v-- {
		out = append(out, clientpages.Version{Version: v})
	}
	return out
}

func TestListVersionsFollowsTheCursorUpToTheLimit(t *testing.T) {
	for name, tt := range map[string]struct {
		limit       int
		wantItems   int
		wantBefores []int
		truncated   bool
	}{
		"one batch covers the limit":   {limit: 20, wantItems: 20, wantBefores: []int{0}, truncated: true},
		"the limit spans two batches":  {limit: 60, wantItems: 60, wantBefores: []int{0, 51}, truncated: true},
		"zero reads the whole history": {limit: 0, wantItems: 70, wantBefores: []int{0, 51}},
		"a limit above the history":    {limit: 100, wantItems: 70, wantBefores: []int{0, 51}},
	} {
		t.Run(name, func(t *testing.T) {
			history := &fakeHistory{batches: map[int]clientpages.HistoryBatch{
				0:  {Versions: versions(100, 51), NextBefore: 51},
				51: {Versions: versions(50, 31)},
			}}
			items, result, err := listVersions(context.Background(), history, "pub-1", tt.limit)
			require.NoError(t, err)
			assert.Len(t, items, tt.wantItems)
			assert.Equal(t, 100, items[0].Version, "newest first")
			assert.Equal(t, tt.wantBefores, history.befores)
			assert.Equal(t, tt.truncated, result.Truncated())
			assert.Equal(t, tt.wantItems, result.Returned())
		})
	}
}

func TestListVersionsStopsAtTheCap(t *testing.T) {
	batches := map[int]clientpages.HistoryBatch{}
	for top := 1200; top > 0; top -= 50 {
		batches[top+1] = clientpages.HistoryBatch{Versions: versions(top, top-49), NextBefore: top - 49}
	}
	batches[0] = batches[1201]
	items, result, err := listVersions(context.Background(), &fakeHistory{batches: batches}, "pub-1", 0)
	require.NoError(t, err)
	assert.Len(t, items, maxListed)
	assert.True(t, result.Truncated())
	require.NotNil(t, result.Cap())
	assert.Equal(t, maxListed, *result.Cap(), "--limit 0 hit the cap")

	_, result, err = listVersions(context.Background(), &fakeHistory{batches: batches}, "pub-1", 20)
	require.NoError(t, err)
	assert.True(t, result.Truncated())
	assert.Nil(t, result.Cap())
}

// runEmitVersions encodes a versions page the way the command does, for the
// given flags.
func runEmitVersions(t *testing.T, items []clientpages.Version, result cmdio.ListResult, args ...string) (string, string) {
	t.Helper()
	opts := &listVersionsOpts{Page: "pub-1"}
	flags := pflag.NewFlagSet("test", pflag.ContinueOnError)
	opts.setup(flags)
	require.NoError(t, flags.Parse(args))
	require.NoError(t, opts.Validate())
	var out, errOut bytes.Buffer
	argv := append([]string{"gcx", "pages", "catalog", "list-versions", "pub-1"}, args...)
	require.NoError(t, emitVersions(&out, &errOut, &opts.IO, flags, "pub-1", items, result, argv))
	return out.String(), errOut.String()
}

func TestListVersionsJSONEnvelopeCarriesThePageIDAsContext(t *testing.T) {
	items := versions(3, 1)
	stdout, stderr := runEmitVersions(t, items, cmdio.PagedList(3, 20, false, maxListed), "-o", "json")
	assert.Empty(t, stderr)
	assert.JSONEq(t, `{"type":"gcx.list","schema_version":"1",
		"metadata":{"truncated":false,"limits":{"requested":20,"hardcap":null},
		"counts":{"returned":3,"total":3},
		"filters":{"applied":{},"available":[]},
		"next":null,"warnings":[],"context":{"pageId":"pub-1"}},
		"items":[
			{"version":3,"revisionId":"","publishedAt":"0001-01-01T00:00:00Z","title":""},
			{"version":2,"revisionId":"","publishedAt":"0001-01-01T00:00:00Z","title":""},
			{"version":1,"revisionId":"","publishedAt":"0001-01-01T00:00:00Z","title":""}]}`, stdout)
}

func TestListVersionsTruncatedEnvelopeAndHint(t *testing.T) {
	stdout, stderr := runEmitVersions(t, versions(20, 1), cmdio.PagedList(20, 20, true, maxListed), "-o", "json")
	var got struct {
		Metadata struct {
			Truncated bool    `json:"truncated"`
			Next      *string `json:"next"`
			Counts    struct {
				Total *int `json:"total"`
			} `json:"counts"`
			Context map[string]any `json:"context"`
		} `json:"metadata"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.True(t, got.Metadata.Truncated)
	assert.Nil(t, got.Metadata.Counts.Total)
	require.NotNil(t, got.Metadata.Next)
	assert.Contains(t, *got.Metadata.Next, "--limit 40")
	assert.Equal(t, "pub-1", got.Metadata.Context["pageId"])
	assert.Contains(t, stderr, "showing first 20")
}

func TestListVersionsYAMLKeyOrder(t *testing.T) {
	stdout, _ := runEmitVersions(t, versions(2, 1), cmdio.PagedList(2, 20, false, maxListed), "-o", "yaml")
	last := -1
	for _, key := range []string{"\ntype: ", "\nschema_version: ", "\nmetadata:", "\nitems:"} {
		idx := strings.Index("\n"+stdout, key)
		require.Greater(t, idx, last, "key %q out of order in:\n%s", key, stdout)
		last = idx
	}
	assert.Contains(t, stdout, "pageId: pub-1")
}

func TestListVersionsTextOutputIsUnchanged(t *testing.T) {
	stdout, _ := runEmitVersions(t, []clientpages.Version{{Version: 2, Title: "T", PublishedBy: "ana", Summary: "S"}}, cmdio.PagedList(1, 20, false, maxListed), "-o", "text")
	assert.Contains(t, stdout, "VERSION")
	assert.Contains(t, stdout, "ana")
	assert.NotContains(t, stdout, "gcx.list")
}

func TestListVersionsRefusesACursorThatDoesNotAdvance(t *testing.T) {
	for name, batches := range map[string]map[int]clientpages.HistoryBatch{
		"the same cursor again": {0: {Versions: versions(100, 51), NextBefore: 51}, 51: {Versions: versions(50, 41), NextBefore: 51}},
		"an empty batch":        {0: {Versions: []clientpages.Version{}, NextBefore: 51}},
	} {
		t.Run(name, func(t *testing.T) {
			history := &fakeHistory{batches: batches}
			_, _, err := listVersions(context.Background(), history, "pub-1", 0)
			require.ErrorContains(t, err, "did not advance")
			assert.LessOrEqual(t, len(history.befores), 2, "no loop")
		})
	}
}

func TestListVersionsOfAPageWithoutHistoryIsEmpty(t *testing.T) {
	items, result, err := listVersions(context.Background(), &fakeHistory{batches: map[int]clientpages.HistoryBatch{0: {Versions: []clientpages.Version{}}}}, "pub-1", 20)
	require.NoError(t, err)
	assert.NotNil(t, items, "an empty list is [] in JSON")
	assert.False(t, result.Truncated())

	var out bytes.Buffer
	require.NoError(t, renderVersions(&out, versionsResult{PageID: "pub-1", Items: items}))
	assert.Equal(t, "No versions found.\n", out.String())
}

func TestRenderVersions(t *testing.T) {
	result := versionsResult{PageID: "pub-1", Items: []clientpages.Version{
		{Version: 3, Title: "Checkout health", PublishedBy: "ana", Summary: "Added the latency panel."},
		{Version: 2, Title: "Checkout health", SummaryPending: true},
		{Version: 1, Title: "Checkout", RestoredFrom: 0},
	}}
	var out bytes.Buffer
	require.NoError(t, renderVersions(&out, result))
	for _, want := range []string{"VERSION", "Added the latency panel.", "(summary pending)", "ana", "Checkout"} {
		assert.Contains(t, out.String(), want)
	}
}
