package onboard

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/huh/v2"
	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stubPrompt(t *testing.T, interactive bool, answer string, err error) (*prompter, *int) {
	t.Helper()
	calls := 0
	return &prompter{
		canPrompt: func() bool { return interactive },
		promptProjectID: func() (string, error) {
			calls++
			return answer, err
		},
	}, &calls
}

func TestResolveProject(t *testing.T) {
	t.Run("flag wins without prompting", func(t *testing.T) {
		prompter, calls := stubPrompt(t, true, "prompted", nil)
		opts := &gcpOpts{prompter: prompter}
		p, err := opts.resolveProject("from-flag", "from-key", "missing")
		require.NoError(t, err)
		assert.Equal(t, "from-flag", p)
		assert.Zero(t, *calls)
	})
	t.Run("invalid flag is rejected", func(t *testing.T) {
		prompter, _ := stubPrompt(t, true, "", nil)
		opts := &gcpOpts{prompter: prompter}
		_, err := opts.resolveProject("My Project", "", "missing")
		assert.ErrorContains(t, err, "not a project ID")
	})
	t.Run("key project without prompting", func(t *testing.T) {
		prompter, calls := stubPrompt(t, true, "prompted", nil)
		opts := &gcpOpts{prompter: prompter}
		p, err := opts.resolveProject("", "from-key", "missing")
		require.NoError(t, err)
		assert.Equal(t, "from-key", p)
		assert.Zero(t, *calls)
	})
	t.Run("prompts at a terminal", func(t *testing.T) {
		prompter, calls := stubPrompt(t, true, "sriram-dev", nil)
		opts := &gcpOpts{prompter: prompter}
		p, err := opts.resolveProject("", "", "missing")
		require.NoError(t, err)
		assert.Equal(t, "sriram-dev", p)
		assert.Equal(t, 1, *calls)
	})
	t.Run("unattended callers get the error, never a prompt", func(t *testing.T) {
		prompter, calls := stubPrompt(t, false, "prompted", nil)
		opts := &gcpOpts{prompter: prompter}
		_, err := opts.resolveProject("", "", "--project is required")
		require.EqualError(t, err, "--project is required")
		assert.Zero(t, *calls)
	})
	t.Run("abort is passed through", func(t *testing.T) {
		prompter, _ := stubPrompt(t, true, "", huh.ErrUserAborted)
		opts := &gcpOpts{prompter: prompter}
		_, err := opts.resolveProject("", "", "missing")
		assert.ErrorIs(t, err, huh.ErrUserAborted)
	})
}

func TestGCPTextCodec(t *testing.T) {
	var b strings.Builder
	require.NoError(t, (&gcpTextCodec{}).Encode(&b, gcpResult{
		Setup: []gcp.NextStep{{Issue: "Enable APIs", Commands: []string{"gcloud services enable x"}}},
	}))
	assert.Equal(t, "\nSetup:\n  1. Enable APIs\n       gcloud services enable x\n", b.String())

	b.Reset()
	require.NoError(t, (&gcpTextCodec{}).Encode(&b, gcpResult{
		Datasources: []gcpDatasourceResult{
			{UID: "cm", Type: "stackdriver", Action: gcp.ActionCreate, Health: "OK"},
			{UID: "bq", Type: "grafana-bigquery-datasource", Action: gcp.ActionSkip},
		},
		NextSteps: []gcp.NextStep{{Issue: "bq already exists; pass --adopt"}},
	}))
	assert.Equal(t, "Datasources:\n"+
		"  create  cm (stackdriver)  health: OK\n"+
		"  skip    bq (grafana-bigquery-datasource)\n"+
		"\nNext steps:\n  1. bq already exists; pass --adopt\n", b.String())

	assert.Error(t, (&gcpTextCodec{}).Encode(&b, "not a result"))
}

func stubChoices(t *testing.T, choices ...stepChoice) (func(int, int) (stepChoice, error), *int) {
	t.Helper()
	asked := 0
	choose := func(i, n int) (stepChoice, error) {
		require.Less(t, asked, len(choices), "asked more often than expected")
		assert.Equal(t, 3, n)
		c := choices[asked]
		asked++
		return c, nil
	}
	return choose, &asked
}

func testSteps() []gcp.NextStep {
	return []gcp.NextStep{
		{Issue: "Enable APIs", Commands: []string{"gcloud services enable x"}},
		{Issue: "Create account", Commands: []string{"gcloud iam service-accounts create y"}},
		{Issue: "Run onboarding", Commands: []string{"gcx datasources onboard gcp --key-file k"}},
	}
}

func TestWalkSetup(t *testing.T) {
	t.Run("one step at a time, then run", func(t *testing.T) {
		choose, asked := stubChoices(t, choiceNext, choiceNext, choiceRunNow)
		var b strings.Builder
		runNow, err := walkSetup(&b, testSteps(), func() error { return nil }, choose)
		require.NoError(t, err)
		assert.True(t, runNow)
		assert.Equal(t, 3, *asked)
		out := b.String()
		assert.Contains(t, out, "Step 1 of 3: Enable APIs\n  gcloud services enable x\n")
		assert.Contains(t, out, "Step 3 of 3: Run onboarding\n")
	})
	t.Run("show all remaining keeps the numbering", func(t *testing.T) {
		choose, asked := stubChoices(t, choiceShowAll)
		var b strings.Builder
		runNow, err := walkSetup(&b, testSteps(), func() error { return nil }, choose)
		require.NoError(t, err)
		assert.False(t, runNow)
		assert.Equal(t, 1, *asked)
		assert.Contains(t, b.String(), "Remaining steps:\n  2. Create account\n       gcloud iam service-accounts create y\n  3. Run onboarding")
	})
	t.Run("quit stops early", func(t *testing.T) {
		choose, _ := stubChoices(t, choiceNext, choiceQuit)
		var b strings.Builder
		runNow, err := walkSetup(&b, testSteps(), func() error { return nil }, choose)
		require.NoError(t, err)
		assert.False(t, runNow)
		assert.NotContains(t, b.String(), "Step 3 of 3")
	})
	t.Run("ctrl-c is passed through", func(t *testing.T) {
		choose := func(int, int) (stepChoice, error) { return 0, huh.ErrUserAborted }
		_, err := walkSetup(&strings.Builder{}, testSteps(), func() error { return nil }, choose)
		assert.ErrorIs(t, err, huh.ErrUserAborted)
	})
}

func TestWalkthroughOnlyForPeople(t *testing.T) {
	prompter, _ := stubPrompt(t, true, "", nil)
	assert.True(t, (&gcpOpts{prompter: prompter}).walkthrough(), "terminal, default output")
	assert.True(t, (&gcpOpts{prompter: prompter, IO: cmdio.Options{OutputFormat: "text"}}).walkthrough())
	assert.False(t, (&gcpOpts{prompter: prompter, AllSteps: true}).walkthrough())
	assert.False(t, (&gcpOpts{prompter: prompter, PrintSetup: true}).walkthrough())
	assert.False(t, (&gcpOpts{prompter: prompter, IO: cmdio.Options{OutputFormat: "yaml"}}).walkthrough())

	prompter, _ = stubPrompt(t, false, "", nil)
	assert.False(t, (&gcpOpts{prompter: prompter}).walkthrough(), "scripts and agents get every step at once")
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	p, err := expandHome("~/.config/gcx/keys/k.json")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".config/gcx/keys/k.json"), p)
	p, err = expandHome("/abs/k.json")
	require.NoError(t, err)
	assert.Equal(t, "/abs/k.json", p)
}

func TestWalkSetupWaitsForKey(t *testing.T) {
	choose, asked := stubChoices(t, choiceNext, choiceNext, choiceRunNow, choiceRunNow)
	checks := 0
	ready := func() error {
		checks++
		if checks == 1 {
			return errors.New("key.json does not exist yet")
		}
		return nil
	}
	var b strings.Builder
	runNow, err := walkSetup(&b, testSteps(), ready, choose)
	require.NoError(t, err)
	assert.True(t, runNow, "the second try runs once the key exists")
	assert.Equal(t, 4, *asked, "the last step is offered again")
	assert.Contains(t, b.String(), "Not yet: key.json does not exist yet\n")
}
