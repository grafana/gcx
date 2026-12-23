package scripts_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	staleWorkflowPath = "../.github/workflows/stale.yml"
	replyWorkflowPath = "../.github/workflows/issue-author-reply.yml"
	// actions/stale v11.0.0.
	staleActionSHA = "4391f3da665fdf50b6810c1a66712fb9ba21aa93"
	repoGuard      = "github.repository == 'grafana/gcx'"
)

// Any workflow file, reduced to what the shape checks read.
type genericWorkflow struct {
	// A nil map means the key is absent; `permissions: {}` is an empty map.
	Permissions map[string]string `yaml:"permissions"`
	Jobs        map[string]struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []struct {
			Name  string            `yaml:"name"`
			Uses  string            `yaml:"uses"`
			Run   string            `yaml:"run"`
			Shell string            `yaml:"shell"`
			Env   map[string]string `yaml:"env"`
			With  map[string]any    `yaml:"with"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func loadWorkflowFile(t *testing.T, path, job string) genericWorkflow {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var workflow genericWorkflow
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	if _, ok := workflow.Jobs[job]; !ok {
		t.Fatalf("%s: the %s job is missing", path, job)
	}
	return workflow
}

func TestStaleWorkflowShape(t *testing.T) {
	workflow := loadWorkflowFile(t, staleWorkflowPath, "stale")
	job := workflow.Jobs["stale"]

	if workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Errorf("top-level permissions = %v, want an explicit empty map", workflow.Permissions)
	}
	if got := job.Permissions; len(got) != 1 || got["issues"] != "write" {
		t.Errorf("job permissions = %v, want only issues: write", got)
	}
	if !strings.Contains(job.If, repoGuard) {
		t.Errorf("job condition %q lacks the repo guard", job.If)
	}
	if len(job.Steps) != 1 {
		t.Fatalf("stale job has %d steps, want 1", len(job.Steps))
	}
	step := job.Steps[0]
	if want := "actions/stale@" + staleActionSHA; !strings.HasPrefix(step.Uses, want) {
		t.Errorf("action = %q, want it pinned to %s", step.Uses, want)
	}
	if !regexp.MustCompile(`^actions/stale@[0-9a-f]{40}\b`).MatchString(step.Uses) {
		t.Errorf("action %q must be pinned to a full commit SHA", step.Uses)
	}

	for key, want := range map[string]any{
		"only-labels":          "status/needs-author",
		"days-before-stale":    30,
		"days-before-close":    14,
		"days-before-pr-stale": -1, // PRs stay out of this job,
		"days-before-pr-close": -1, // or already-stale PRs would still close.
		"stale-issue-label":    "status/stale",
		"exempt-issue-labels":  "status/frozen",
		"close-issue-reason":   "not_planned",
		"stale-issue-message": "This issue has been waiting on a reply from you for 30 days. " +
			"Any comment keeps it open; otherwise it closes in 14 days.",
		"close-issue-message": "Closing, since we haven't heard back in 44 days. " +
			"If this still matters, comment here and it will reopen.",
	} {
		got, ok := step.With[key]
		if !ok {
			t.Errorf("input %q is missing", key)
			continue
		}
		if s, isString := got.(string); isString {
			got = strings.TrimSpace(s)
		}
		if got != want {
			t.Errorf("%s = %v, want %v", key, got, want)
		}
	}
	for key := range step.With {
		if strings.HasPrefix(key, "stale-pr-") || strings.HasPrefix(key, "close-pr-") {
			t.Errorf("input %q configures PRs, which this job must not touch", key)
		}
	}
}

// The five conditions the reply job runs under. Dropping any one widens who
// can trigger a write, so each is pinned on its own.
func replyConditions() []string {
	return []string{
		repoGuard,
		"github.event.issue.pull_request == null",
		"contains(github.event.issue.labels.*.name, 'status/needs-author')",
		"github.event.comment.user.login == github.event.issue.user.login",
		"github.event.comment.user.type != 'Bot'",
	}
}

func TestIssueAuthorReplyWorkflowShape(t *testing.T) {
	workflow := loadWorkflowFile(t, replyWorkflowPath, "swap")
	job := workflow.Jobs["swap"]

	if workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Errorf("top-level permissions = %v, want an explicit empty map", workflow.Permissions)
	}
	if got := job.Permissions; len(got) != 1 || got["issues"] != "write" {
		t.Errorf("job permissions = %v, want only issues: write", got)
	}
	for _, want := range replyConditions() {
		if !strings.Contains(job.If, want) {
			t.Errorf("job condition lacks %q:\n%s", want, job.If)
		}
	}
	if got := strings.Count(job.If, "&&"); got != len(replyConditions())-1 {
		t.Errorf("job condition joins %d clauses with &&, want %d", got+1, len(replyConditions()))
	}
	if strings.Contains(job.If, "||") {
		t.Error("job condition must be a pure conjunction")
	}
	for _, step := range job.Steps {
		if strings.HasPrefix(step.Uses, "actions/checkout") {
			t.Errorf("step %q checks out code; the reply job must not", step.Name)
		}
	}
}

// No run script may contain an expression, and nothing may read the comment
// body or title: both are attacker-controlled text.
func TestStaleWorkflowsKeepExpressionsOutOfScripts(t *testing.T) {
	for _, tt := range []struct{ path, job string }{
		{staleWorkflowPath, "stale"},
		{replyWorkflowPath, "swap"},
	} {
		t.Run(filepath.Base(tt.path), func(t *testing.T) {
			data, err := os.ReadFile(tt.path)
			if err != nil {
				t.Fatal(err)
			}
			for _, banned := range []string{"github.event.comment.body", "github.event.issue.title", "github.event.issue.body"} {
				if strings.Contains(string(data), banned) {
					t.Errorf("workflow reads %s", banned)
				}
			}
			for _, step := range loadWorkflowFile(t, tt.path, tt.job).Jobs[tt.job].Steps {
				if strings.Contains(step.Run, "${{") {
					t.Errorf("step %q interpolates an expression inside run:; pass it through env:", step.Name)
				}
				if step.Run != "" && step.Shell != "bash" {
					t.Errorf("step %q needs shell: bash for pipefail", step.Name)
				}
			}
		})
	}
}

// Stands in for gh: records each invocation as one line.
const issueGH = `#!/usr/bin/env bash
set -uo pipefail
printf '%s\n' "$*" >> "$TEST_DIR/calls"
`

func TestIssueAuthorReplyBehaviour(t *testing.T) {
	skipWindowsShellTest(t)
	var script string
	for _, step := range loadWorkflowFile(t, replyWorkflowPath, "swap").Jobs["swap"].Steps {
		if step.Run != "" {
			if step.Shell != "bash" {
				t.Fatalf("%q needs explicit bash", step.Name)
			}
			script = step.Run
		}
	}
	if script == "" {
		t.Fatal("the reply job has no script step")
	}

	const (
		swap    = "issue edit 7 --remove-label status/needs-author --add-label status/needs-triage"
		unstale = "issue edit 7 --remove-label status/stale"
	)
	for _, tt := range []struct {
		name, state, stale string
		want               []string
	}{
		{name: "open without stale swaps the status once", state: "open", stale: "false", want: []string{swap}},
		{name: "open with stale swaps the status and clears stale", state: "open", stale: "true", want: []string{swap, unstale}},
		{name: "closed by the stale job is reopened, then swapped", state: "closed", stale: "true", want: []string{"issue reopen 7", swap, unstale}},
		{name: "closed for another reason stays closed and untouched", state: "closed", stale: "false", want: nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(issueGH), 0o700); err != nil { // #nosec G306 -- Executable test stub in t.TempDir.
				t.Fatal(err)
			}
			// The script is the checked-in workflow step, run against a stub gh; no external input.
			cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-eo", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(),
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"TEST_DIR="+dir,
				"GH_TOKEN=unused", "GH_REPO=grafana/gcx",
				"ISSUE=7", "STATE="+tt.state, "STALE="+tt.stale,
			)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("step failed: %v: %s", err, out)
			}
			if got := readLines(filepath.Join(dir, "calls")); !slices.Equal(got, tt.want) {
				t.Errorf("gh calls = %q, want %q", got, tt.want)
			}
		})
	}
}
