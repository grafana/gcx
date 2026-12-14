package k6

import (
	"bufio"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

func TestSlugifyK8sName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"My Load Test", "my-load-test"},
		{"  --api / checkout--  ", "api-checkout"},
		{strings.Repeat("a", 70), strings.Repeat("a", 63)},
		{"テスト", "k6-test"},
		{"!!!", "k6-test"},
		{"", "k6-test"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, slugifyK8sName(tt.in))
		})
	}
}

func TestTestrunK8sManifestsNeverEmitsEmptyNames(t *testing.T) {
	out, err := testrunK8sManifests("ns", "secret", "テスト", "export default function() {}", 1, 7, false)
	require.NoError(t, err)
	assert.Contains(t, out, "name: k6-test\n")
	assert.Contains(t, out, "name: k6-test-script\n")
	assert.NotContains(t, out, "name: \n")
	assert.NotContains(t, out, "name: -script")
	assert.NotContains(t, out, "token: \n")
}

// kubectl's parser breaks lines on more than \n, so the script must survive
// every YAML line break without leaving test.js or adding ConfigMap keys.
func TestTestrunK8sManifestsKeepsScriptContained(t *testing.T) {
	tests := []struct{ name, script string }{
		{"indented first line", "  // indented first line\nexport default function () {}"},
		{"unindented first line", "// first line\nexport default function () {}"},
		{"carriage return", "// a\r  extra: x\nexport default function () {}"},
		{"next line", "// a\u0085  extra: x\nexport default function () {}"},
		{"line separator", "// a\u2028  extra: x\nexport default function () {}"},
		{"paragraph separator", "// a\u2029  extra: x\nexport default function () {}"},
		{"C1 control", "// a\u009f b\nexport default function () {}"},
		{"document separator", "// a\n---\nextra: x\nexport default function () {}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			manifest, err := testrunK8sManifests("default", "token", "test", tt.script, 1, 1, false)
			require.NoError(t, err)
			reader := k8syaml.NewYAMLReader(bufio.NewReader(strings.NewReader(manifest)))
			var docs []map[string]any
			for {
				doc, err := reader.Read()
				if err != nil {
					break
				}
				var obj map[string]any
				require.NoError(t, yaml.Unmarshal(doc, &obj))
				if obj != nil {
					docs = append(docs, obj)
				}
			}
			require.Len(t, docs, 2)
			require.Equal(t, "ConfigMap", docs[0]["kind"])
			require.Equal(t, map[string]any{"test.js": injectCloudOptions(tt.script, 1, "test")}, docs[0]["data"])
		})
	}
}
