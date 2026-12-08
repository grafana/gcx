package annotations_test

import (
	"io"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/annotations"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestInvalidInputIsUsageError(t *testing.T) {
	loader := mutationLoader{host: "http://127.0.0.1:1"}
	for _, tt := range []struct {
		name  string
		build func(annotations.RESTConfigLoader) *cobra.Command
		args  []string
		stdin string
	}{
		{"list negative limit", annotations.NewListCommandForTest, []string{"--limit", "-1"}, ""},
		{"list since with from", annotations.NewListCommandForTest, []string{"--since", "1h", "--from", "1000"}, ""},
		{"list bad since", annotations.NewListCommandForTest, []string{"--since", "soon"}, ""},
		{"list inverted range", annotations.NewListCommandForTest, []string{"--from", "2000", "--to", "1000"}, ""},
		{"list bad format", annotations.NewListCommandForTest, []string{"-o", "xml"}, ""},
		{"get bad id", annotations.NewGetCommandForTest, []string{"abc"}, ""},
		{"get zero id", annotations.NewGetCommandForTest, []string{"0"}, ""},
		{"create without text", annotations.NewCreateCommandForTest, []string{"-f", "-"}, `{"tags":["a"]}`},
		{"create empty file flag", annotations.NewCreateCommandForTest, []string{"-f", ""}, ""},
		{"update bad id", annotations.NewUpdateCommandForTest, []string{"abc", "-f", "-"}, `{"text":"x"}`},
		{"update id only patch", annotations.NewUpdateCommandForTest, []string{"42", "-f", "-"}, `{"id":42}`},
		{"update empty patch", annotations.NewUpdateCommandForTest, []string{"42", "-f", "-"}, `{}`},
		{"list-tags zero limit", annotations.NewTagsCommandForTest, []string{"--limit", "0"}, ""},
		{"list-tags bad format", annotations.NewTagsCommandForTest, []string{"-o", "xml"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := tt.build(loader)
			cmd.SetIn(strings.NewReader(tt.stdin))
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args)
			var usage *gcxerrors.UsageError
			require.ErrorAs(t, cmd.Execute(), &usage)
		})
	}
}
