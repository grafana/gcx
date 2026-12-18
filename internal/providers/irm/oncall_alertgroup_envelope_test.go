//nolint:testpackage // white-box tests require access to unexported IRM types and helpers
package irm

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/testutils"
)

// runAlertGroupListRaw runs `alert-groups list` and returns stdout and stderr
// without decoding, for the formats the JSON payload helper cannot read.
func runAlertGroupListRaw(t *testing.T, client OnCallAPI, args ...string) (string, string) {
	t.Helper()
	resetAgentMode(t)
	testutils.PinArgv(t, append([]string{"gcx", "irm", "oncall", "alert-groups", "list"}, args...)...)

	cmd := newAlertGroupListCommand(&fakeLoader{client: client})
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("alert-groups list: %v\nstderr=%s", err, stderr.String())
	}
	return stdout.String(), stderr.String()
}

type appliedPayload struct {
	Metadata struct {
		Warnings []string `json:"warnings"`
		Filters  struct {
			Applied   map[string]any `json:"applied"`
			Available []string       `json:"available"`
		} `json:"filters"`
	} `json:"metadata"`
}

func appliedOf(t *testing.T, client OnCallAPI, args ...string) appliedPayload {
	t.Helper()
	stdout, _ := runAlertGroupListRaw(t, client, append([]string{"-o", "json"}, args...)...)
	var got appliedPayload
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, stdout)
	}
	return got
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAlertGroupList_DefaultsAreAppliedFilters(t *testing.T) {
	got := appliedOf(t, &fakeRichListAPI{items: rawAlertGroups(1)})
	want := `{"--include-child-groups":false,"--state":["firing","acknowledged","silenced"]}`
	if s := jsonOf(t, got.Metadata.Filters.Applied); s != want {
		t.Errorf("applied = %s, want %s (the defaults narrow the list)", s, want)
	}
	// Every applied key is a real flag listed in available.
	for key := range got.Metadata.Filters.Applied {
		if !slices.Contains(got.Metadata.Filters.Available, key) {
			t.Errorf("applied key %s is not in available %v", key, got.Metadata.Filters.Available)
		}
	}
	for _, notFilter := range []string{"--all", "--limit"} {
		for _, name := range got.Metadata.Filters.Available {
			if name == notFilter {
				t.Errorf("available lists %s, which is not a filter", notFilter)
			}
		}
	}
}

func TestAlertGroupList_AppliedFiltersFollowTheFlags(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"all bypasses the defaults", []string{"--all"}, `{}`},
		{"explicit state wins and canonicalizes aliases", []string{"--state", "ack,resolved", "--include-child-groups"}, `{"--state":["acknowledged","resolved"]}`},
		{"child groups keep the state default", []string{"--include-child-groups"}, `{"--state":["firing","acknowledged","silenced"]}`},
		{"a typed team joins the defaults", []string{"--team", "T1"}, `{"--include-child-groups":false,"--state":["firing","acknowledged","silenced"],"--team":["T1"]}`},
		{"a false bool narrows nothing", []string{"--all", "--mine=false"}, `{}`},
		{"a true bool does", []string{"--all", "--mine"}, `{"--mine":true}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := appliedOf(t, &fakeRichListAPI{items: rawAlertGroups(1)}, tt.args...)
			if s := jsonOf(t, got.Metadata.Filters.Applied); s != tt.want {
				t.Errorf("applied = %s, want %s", s, tt.want)
			}
		})
	}
}

// TestAlertGroupList_EmptyPageIsAnEmptyArray: an empty result keeps items as
// [] and still reports the filters that produced it.
func TestAlertGroupList_EmptyPageIsAnEmptyArray(t *testing.T) {
	stdout, _ := runAlertGroupListRaw(t, &fakeRichListAPI{}, "-o", "json")
	if !strings.Contains(stdout, `"items": []`) {
		t.Errorf("stdout lacks an empty items array:\n%s", stdout)
	}
	var got struct {
		Metadata struct {
			Truncated bool `json:"truncated"`
			Counts    struct {
				Returned int  `json:"returned"`
				Total    *int `json:"total"`
			} `json:"counts"`
			Filters struct {
				Applied map[string]any `json:"applied"`
			} `json:"filters"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	if got.Metadata.Truncated || got.Metadata.Counts.Returned != 0 || got.Metadata.Counts.Total == nil || *got.Metadata.Counts.Total != 0 {
		t.Errorf("metadata = %+v, want a complete empty page", got.Metadata)
	}
	if got.Metadata.Filters.Applied["--include-child-groups"] != false {
		t.Errorf("applied = %v, want the default filters on an empty page too", got.Metadata.Filters.Applied)
	}
}

// TestAlertGroupList_LegacyPathNamesIgnoredFiltersAsWarnings: the public API
// ignores several flags. They must not show as applied, and the warning is in
// the payload as well as on stderr.
func TestAlertGroupList_LegacyPathNamesIgnoredFiltersAsWarnings(t *testing.T) {
	stdout, stderr := runAlertGroupListRaw(t, &fakeLegacyListAPI{items: []AlertGroup{{PK: "AG1"}}},
		"-o", "json", "--mine", "--escalation-chain", "EC1", "--to", "2026-01-31T00:00:00Z", "--team", "T1", "--from", "2026-01-01T00:00:00Z")
	var got appliedPayload
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatal(err)
	}
	want := `{"--from":"2026-01-01T00:00:00Z","--state":["firing","acknowledged","silenced"],"--team":["T1"]}`
	if s := jsonOf(t, got.Metadata.Filters.Applied); s != want {
		t.Errorf("applied = %s, want %s (honored filters only)", s, want)
	}
	if len(got.Metadata.Warnings) != 1 {
		t.Fatalf("warnings = %v, want one", got.Metadata.Warnings)
	}
	for _, flag := range []string{"--mine", "--escalation-chain", "--to"} {
		if !strings.Contains(got.Metadata.Warnings[0], flag) {
			t.Errorf("warning %q does not name %s", got.Metadata.Warnings[0], flag)
		}
		for _, name := range got.Metadata.Filters.Available {
			if name == flag {
				t.Errorf("available lists %s, which this path ignores", flag)
			}
		}
	}
	if !strings.Contains(stderr, got.Metadata.Warnings[0]) {
		t.Errorf("stderr lacks the warning %q:\n%s", got.Metadata.Warnings[0], stderr)
	}
}

// The default root-only filter is one the public API cannot apply, so a
// default run warns about it; --all leaves nothing to ignore.
func TestAlertGroupList_LegacyPathWarnsOnlyAboutWhatItIgnores(t *testing.T) {
	got := appliedOf(t, &fakeLegacyListAPI{items: []AlertGroup{{PK: "AG1"}}})
	if len(got.Metadata.Warnings) != 1 || !strings.Contains(got.Metadata.Warnings[0], "is_root") {
		t.Errorf("warnings = %v, want the is_root warning", got.Metadata.Warnings)
	}
	if _, ok := got.Metadata.Filters.Applied["--include-child-groups"]; ok {
		t.Errorf("applied = %v, want no --include-child-groups: this path ignores root-only", got.Metadata.Filters.Applied)
	}

	got = appliedOf(t, &fakeLegacyListAPI{items: []AlertGroup{{PK: "AG1"}}}, "--all")
	if len(got.Metadata.Warnings) != 0 {
		t.Errorf("warnings = %v, want none with --all", got.Metadata.Warnings)
	}
}

// TestAlertGroupList_YAMLKeepsTheEnvelopeKeyOrder pins type, schema_version,
// metadata, items for the command's ordered YAML codec.
func TestAlertGroupList_YAMLKeepsTheEnvelopeKeyOrder(t *testing.T) {
	for name, client := range map[string]OnCallAPI{
		"rich":   &fakeRichListAPI{items: rawAlertGroups(1)},
		"legacy": &fakeLegacyListAPI{items: []AlertGroup{{PK: "AG1"}}},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, _ := runAlertGroupListRaw(t, client, "-o", "yaml")
			last := -1
			for _, key := range []string{"\ntype: ", "\nschema_version: ", "\nmetadata:", "\nitems:"} {
				idx := strings.Index("\n"+stdout, key)
				if idx <= last {
					t.Fatalf("key %q out of order in:\n%s", key, stdout)
				}
				last = idx
			}
			if !strings.Contains(stdout, "truncated: false") {
				t.Errorf("yaml lacks metadata.truncated:\n%s", stdout)
			}
		})
	}
}

func TestAlertGroupList_AgentsFormatIsTheEnvelope(t *testing.T) {
	stdout, _ := runAlertGroupListRaw(t, &fakeRichListAPI{items: rawAlertGroups(2)}, "-o", "agents")
	var got struct {
		Type  string           `json:"type"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(stdout), &got); err != nil {
		t.Fatalf("agents output is not JSON: %v\n%s", err, stdout)
	}
	if got.Type != "gcx.list" || len(got.Items) != 2 {
		t.Errorf("type = %q, items = %d, want gcx.list with 2 items", got.Type, len(got.Items))
	}
}

// TestAlertGroupList_TableHasNoEnvelope: the human formats keep rendering the
// alert groups, not the envelope.
func TestAlertGroupList_TableHasNoEnvelope(t *testing.T) {
	for _, format := range []string{"table", "wide"} {
		t.Run(format, func(t *testing.T) {
			stdout, _ := runAlertGroupListRaw(t, &fakeRichListAPI{items: rawAlertGroups(1)}, "-o", format)
			if !strings.Contains(stdout, "AG0") {
				t.Errorf("table lacks the alert group:\n%s", stdout)
			}
			for _, leak := range []string{"gcx.list", "schema_version", "metadata"} {
				if strings.Contains(stdout, leak) {
					t.Errorf("table leaks %q:\n%s", leak, stdout)
				}
			}
		})
	}
}
