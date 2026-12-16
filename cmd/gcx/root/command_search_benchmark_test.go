package root_test

import (
	"encoding/json"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

type commandSearchBenchmarkCase struct {
	ID          string   `json:"id"`
	Stratum     string   `json:"stratum"`
	Area        string   `json:"area"`
	Query       string   `json:"query"`
	Accepted    []string `json:"accepted"`
	Forbidden   []string `json:"forbidden,omitempty"`
	ExpectEmpty bool     `json:"expect_empty"`
}

// TestCommandSearchHoldoutFixtureValid guards the structural integrity of the
// frozen held-out benchmark fixture defined in
// docs/rfcs/2026-12-16-command-search.md:
//   - every accepted and forbidden command path resolves to a live, runnable,
//     non-hidden, non-deprecated, non-excluded command;
//   - every public non-plumbing top-level area in this build has an
//     area_coverage case whose accepted paths include that area;
//   - IDs, queries, strata, forbidden disjointness, and expect_empty flags are
//     consistent.
//
// Search accuracy itself is evaluated by the scoring runner
// (TestCommandSearchBenchmark) shipping with the `gcx commands search`
// implementation PR.
func TestCommandSearchHoldoutFixtureValid(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("testdata/command_search_holdout.json")
	require.NoError(t, err)

	var cases []commandSearchBenchmarkCase
	require.NoError(t, json.Unmarshal(data, &cases))
	require.NotEmpty(t, cases)

	rootCmd := buildRootCmd()
	rootCmd.Use = "gcx"

	validStrata := map[string]bool{
		"area_coverage":       true,
		"unseen_nl":           true,
		"typo":                true,
		"negation_read_write": true,
		"out_of_scope":        true,
	}

	plumbingAreas := map[string]bool{
		"commands":   true,
		"completion": true,
		"help":       true,
		"version":    true,
	}

	seenIDs := make(map[string]bool, len(cases))
	seenQueries := make(map[string]bool, len(cases))
	coveredAreas := make(map[string]bool)
	stratumCounts := make(map[string]int)

	for _, tc := range cases {
		require.NotEmpty(t, tc.ID)
		require.False(t, seenIDs[tc.ID], "duplicate benchmark id %q", tc.ID)
		seenIDs[tc.ID] = true

		require.True(t, validStrata[tc.Stratum], "case %s: invalid stratum %q", tc.ID, tc.Stratum)
		stratumCounts[tc.Stratum]++

		normQuery := strings.ToLower(strings.Join(strings.Fields(tc.Query), " "))
		require.NotEmpty(t, normQuery, "case %s: empty query", tc.ID)
		require.False(t, seenQueries[normQuery], "case %s: duplicate query %q", tc.ID, tc.Query)
		seenQueries[normQuery] = true

		if validateCommandSearchCase(t, rootCmd, tc) && tc.Stratum == "area_coverage" {
			coveredAreas[tc.Area] = true
		}
	}

	for stratum := range validStrata {
		require.Positive(t, stratumCounts[stratum], "missing queries for required stratum %q", stratum)
	}

	for _, top := range rootCmd.Commands() {
		if top.Hidden || top.Deprecated != "" || plumbingAreas[top.Name()] || !hasPublicRunnable(top) {
			continue
		}
		require.True(t, coveredAreas[top.Name()], "top-level area %q has no area_coverage query in testdata/command_search_holdout.json", top.Name())
	}
}

func validateCommandSearchCase(t *testing.T, rootCmd *cobra.Command, tc commandSearchBenchmarkCase) bool {
	t.Helper()

	if tc.Stratum == "out_of_scope" {
		require.True(t, tc.ExpectEmpty, "case %s: out_of_scope must set expect_empty=true", tc.ID)
		require.Empty(t, tc.Area, "case %s: out_of_scope must have empty area", tc.ID)
		require.Empty(t, tc.Accepted, "case %s: out_of_scope must have empty accepted list", tc.ID)
		require.Empty(t, tc.Forbidden, "case %s: out_of_scope must have empty forbidden list", tc.ID)
		return false
	}

	require.False(t, tc.ExpectEmpty, "case %s: in-scope stratum %q must set expect_empty=false", tc.ID, tc.Stratum)
	require.NotEmpty(t, tc.Accepted, "case %s: in-scope query must list accepted commands", tc.ID)
	require.NotEmpty(t, tc.Area, "case %s: in-scope query must name its top-level area", tc.ID)

	if runtime.GOOS == "wasip1" && (tc.Area == "dev" || tc.Area == "ext") {
		return false
	}

	acceptedSet := make(map[string]bool, len(tc.Accepted))
	areaMatched := false
	for _, acceptedPath := range tc.Accepted {
		parts := validateCommandSearchPath(t, rootCmd, tc.ID, acceptedPath)
		acceptedSet[acceptedPath] = true
		if parts[1] == tc.Area {
			areaMatched = true
		}
	}
	require.True(t, areaMatched, "case %s: area %q does not match any accepted command path %v", tc.ID, tc.Area, tc.Accepted)

	for _, forbiddenPath := range tc.Forbidden {
		validateCommandSearchPath(t, rootCmd, tc.ID, forbiddenPath)
		require.False(t, acceptedSet[forbiddenPath], "case %s: command %q cannot be both accepted and forbidden", tc.ID, forbiddenPath)
	}

	return true
}

func validateCommandSearchPath(t *testing.T, rootCmd *cobra.Command, caseID, cmdPath string) []string {
	t.Helper()

	parts := strings.Fields(cmdPath)
	require.GreaterOrEqual(t, len(parts), 2, "case %s: invalid command path %q", caseID, cmdPath)
	require.Equal(t, "gcx", parts[0], "case %s: command path must start with gcx: %q", caseID, cmdPath)
	require.NotEqual(t, "completion", parts[1], "case %s: excluded completion path %q", caseID, cmdPath)
	require.NotEqual(t, "gcx commands search", cmdPath, "case %s: self path %q cannot appear in fixture", caseID, cmdPath)

	leaf, leftover, findErr := rootCmd.Find(parts[1:])
	require.NoError(t, findErr, "case %s: %q not found", caseID, cmdPath)
	require.Empty(t, leftover, "case %s: %q had unmatched tokens %v", caseID, cmdPath, leftover)
	require.Equal(t, cmdPath, leaf.CommandPath(), "case %s: canonical path mismatch", caseID)
	require.True(t, leaf.Runnable(), "case %s: %q is not runnable", caseID, cmdPath)

	for node := leaf; node != nil; node = node.Parent() {
		require.False(t, node.Hidden, "case %s: %q is hidden (via %q)", caseID, cmdPath, node.CommandPath())
		require.Empty(t, node.Deprecated, "case %s: %q is deprecated (via %q)", caseID, cmdPath, node.CommandPath())
	}

	return parts
}

func hasPublicRunnable(cmd *cobra.Command) bool {
	if cmd.Hidden || cmd.Deprecated != "" {
		return false
	}
	if cmd.Runnable() {
		return true
	}
	return slices.ContainsFunc(cmd.Commands(), hasPublicRunnable)
}
