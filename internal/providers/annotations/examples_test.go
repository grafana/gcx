package annotations_test

import (
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/providers/annotations"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEveryFlagHasAnExample(t *testing.T) {
	root := annotations.NewAnnotationsProvider().Commands()[0]
	for _, cmd := range root.Commands() {
		t.Run(cmd.Name(), func(t *testing.T) {
			require.NotEmpty(t, cmd.Example)
			cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
				// The shared output flags are documented once on the output page.
				switch f.Name {
				case "help", "output", "json", "jq":
					return
				}
				used := strings.Contains(cmd.Example, "--"+f.Name+" ") || strings.HasSuffix(cmd.Example, "--"+f.Name) || strings.Contains(cmd.Example, "--"+f.Name+"\n")
				if f.Shorthand != "" {
					used = used || strings.Contains(cmd.Example, " -"+f.Shorthand+" ")
				}
				assert.True(t, used, "flag --%s has no example", f.Name)
			})
		})
	}
}
