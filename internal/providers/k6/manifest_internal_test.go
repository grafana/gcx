package k6

import (
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/require"
)

func TestTestrunManifestPreservesScriptIndentation(t *testing.T) {
	tests := []struct{ name, script string }{
		{"indented first line", "  // indented first line\nexport default function () {}"},
		{"unindented first line", "// first line\nexport default function () {}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest := testrunK8sManifests("default", "token", "test", tt.script, 1, 1, false)
			decoder := yaml.NewDecoder(strings.NewReader(manifest))
			var configmap struct {
				Data map[string]string `yaml:"data"`
			}
			require.NoError(t, decoder.Decode(&configmap))
			require.Equal(t, strings.TrimRight(injectCloudOptions(tt.script, 1, "test"), "\n")+"\n", configmap.Data["test.js"])
		})
	}
}
