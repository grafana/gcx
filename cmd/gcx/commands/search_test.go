package commands_test

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/commands"
	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/agent"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func searchTestTree(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{Use: "gcx", SilenceUsage: true, SilenceErrors: true}
	run := func(*cobra.Command, []string) { t.Fatal("search executed a suggestion") }
	group := &cobra.Command{Use: "widgets", Aliases: []string{"gadgets"}, Short: "Manage widgets", Run: run}
	for _, verb := range []string{"create", "delete", "get", "list", "update", "validate"} {
		leaf := &cobra.Command{Use: verb, Short: verb + " widgets", Run: run}
		leaf.Annotations = map[string]string{
			agent.AnnotationSkill: "widget-guide", agent.AnnotationAvailability: agent.AvailabilityCloudOnly,
			agent.AnnotationStability: agent.StabilityExperimental,
		}
		leaf.Flags().String("filter", "private-default", "Filter by colour")
		group.AddCommand(leaf)
	}
	group.AddCommand(&cobra.Command{Use: "old-widget", Short: "old widget", Deprecated: "use get", Run: run})
	hidden := &cobra.Command{Use: "secret", Hidden: true}
	hidden.AddCommand(&cobra.Command{Use: "widget", Short: "secret widget", Run: run})
	cmd.AddCommand(group, hidden, commands.Command(cmd))
	cmd.InitDefaultCompletionCmd()
	return cmd
}

func TestSearchCommand(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		count   int
		partial bool
		first   string
	}{
		{"default limit", []string{"widgets"}, 5, true, "gcx widgets"},
		{"unlimited", []string{"widgets", "--limit", "0"}, 7, false, "gcx widgets"},
		{"limit one", []string{"widgets list", "--limit", "1"}, 1, false, "gcx widgets list"},
		{"aliases deduplicated", []string{"gadgets", "--limit", "0"}, 7, false, "gcx widgets"},
		{"flags alone cannot qualify", []string{"colour", "--limit", "0"}, 0, false, ""},
		{"defaults excluded", []string{"private-default"}, 0, false, ""},
		{"hidden subtree", []string{"secret"}, 0, false, ""},
		{"deprecated", []string{"old"}, 0, false, ""},
		{"self excluded", []string{"typo"}, 0, false, ""},
		{"completion excluded", []string{"powershell"}, 0, false, ""},
		{"no matches", []string{"zzzxxyyqq"}, 0, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := searchTestTree(t)
			var out, stderr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&stderr)
			args := append([]string{"commands", "search"}, tc.args...)
			cmd.SetArgs(append(args, "-o", "json"))
			require.NoError(t, cmd.Execute())
			var result struct {
				Type          string              `json:"type"`
				SchemaVersion string              `json:"schema_version"`
				Items         []map[string]string `json:"items"`
				Meta          map[string]any      `json:"list_meta"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &result))
			require.Equal(t, "gcx.command_search", result.Type)
			require.Equal(t, "1", result.SchemaVersion)
			require.NotNil(t, result.Items)
			require.Len(t, result.Items, tc.count)
			require.Equal(t, tc.partial, result.Meta != nil)
			if tc.first != "" {
				require.Equal(t, tc.first, result.Items[0]["full_path"])
			}
		})
	}
}

func TestSearchFormatsAndValidation(t *testing.T) {
	for _, tc := range []struct {
		name, contains string
		args           []string
		fail           bool
	}{
		{"missing", "", nil, true},
		{"unquoted", "", []string{"list", "widgets"}, true},
		{"empty", "", []string{""}, true},
		{"whitespace", "", []string{" \t "}, true},
		{"punctuation", "", []string{"!!!"}, true},
		{"negative limit", "", []string{"widgets", "--limit=-1"}, true},
		{"text", "COMMAND", []string{"widgets", "-o", "text"}, false},
		{"empty text", "No strong matches", []string{"zzzxxyyqq", "-o", "text"}, false},
		{"yaml", "full_path:", []string{"widgets", "-o", "yaml"}, false},
		{"fields", "full_path", []string{"widgets", "--json", "full_path"}, false},
		{"discovery", "full_path", []string{"widgets", "--json", "?"}, false},
		{"jq", "gcx widgets", []string{"widgets", "--jq", ".items[0].full_path"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := searchTestTree(t)
			var out, stderr bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&stderr)
			cmd.SetArgs(append([]string{"commands", "search"}, tc.args...))
			err := cmd.Execute()
			if tc.fail {
				require.Error(t, err)
				require.Empty(t, out.String())
				if tc.name != "missing" && tc.name != "unquoted" {
					var usage *fail.UsageError
					require.ErrorAs(t, err, &usage)
				}
				return
			}
			require.NoError(t, err)
			require.Contains(t, out.String(), tc.contains)
			if tc.name == "fields" {
				require.Contains(t, out.String(), "list_meta")
				require.NotContains(t, out.String(), "description")
			}
		})
	}
}

func TestSearchRenamedBinaryAndNestedCompletion(t *testing.T) {
	for _, tc := range []struct{ query, path, invocation string }{
		{"PromQL", "renamed metrics query", ""},
		{"investigate high CPU usage", "renamed agent skills get", "renamed agent skills get debug-with-grafana"},
		{"widgets completion", "renamed widgets completion", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			root := searchTestTree(t)
			root.Use = "renamed"
			run := func(*cobra.Command, []string) { t.Fatal("search executed a suggestion") }
			metrics := &cobra.Command{Use: "metrics"}
			metrics.AddCommand(&cobra.Command{Use: "query", Run: run})
			skills := &cobra.Command{Use: "skills"}
			skills.AddCommand(&cobra.Command{Use: "get", Run: run})
			agentGroup := &cobra.Command{Use: "agent"}
			agentGroup.AddCommand(skills)
			root.AddCommand(metrics, agentGroup)
			widgets, _, err := root.Find([]string{"widgets"})
			require.NoError(t, err)
			widgets.AddCommand(&cobra.Command{Use: "completion", Run: run})
			search, _, err := root.Find([]string{"commands", "search"})
			require.NoError(t, err)
			require.Equal(t, agent.StabilityExperimental, search.Annotations[agent.AnnotationStability])
			var out bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&bytes.Buffer{})
			root.SetArgs([]string{"commands", "search", tc.query, "-o", "json"})
			require.NoError(t, root.Execute())
			var result struct {
				Items []map[string]string `json:"items"`
			}
			require.NoError(t, json.Unmarshal(out.Bytes(), &result))
			require.NotEmpty(t, result.Items)
			require.Equal(t, tc.path, result.Items[0]["full_path"])
			require.Equal(t, tc.invocation, result.Items[0]["invocation"])
		})
	}
}
