package output_test

import (
	"bytes"
	"testing"

	"github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/assert"
)

func TestDetectASCIISymbols_localeMatrix(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want bool // true means ASCII
	}{
		{name: "nothing set assumes UTF-8", env: map[string]string{}, want: false},
		{name: "LANG UTF-8", env: map[string]string{"LANG": "en_US.UTF-8"}, want: false},
		{name: "utf8 spelling", env: map[string]string{"LANG": "C.utf8"}, want: false},
		{name: "LANG C", env: map[string]string{"LANG": "C"}, want: true},
		{name: "LANG POSIX", env: map[string]string{"LANG": "POSIX"}, want: true},
		{name: "legacy charset", env: map[string]string{"LANG": "en_US.ISO-8859-1"}, want: true},
		{name: "LC_ALL overrides LANG", env: map[string]string{"LC_ALL": "C", "LANG": "en_US.UTF-8"}, want: true},
		{name: "LC_CTYPE overrides LANG", env: map[string]string{"LC_CTYPE": "en_US.UTF-8", "LANG": "C"}, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
				t.Setenv(name, tc.env[name])
			}
			assert.Equal(t, tc.want, output.DetectASCIISymbols())
		})
	}
}

func TestStatusSymbols_defaultIsUnicodeRegardlessOfLocale(t *testing.T) {
	t.Setenv("LC_ALL", "C")

	assert.Equal(t, "✔", output.SuccessSymbol())
	assert.Equal(t, "⚠", output.WarningSymbol())
	assert.Equal(t, "✘", output.ErrorSymbol())
	assert.Equal(t, "ℹ", output.InfoSymbol())
}

func TestStatusSymbols_setterSelectsASCII(t *testing.T) {
	output.SetASCIISymbols(true)
	t.Cleanup(func() { output.SetASCIISymbols(false) })

	assert.Equal(t, "[ok]", output.SuccessSymbol())
	assert.Equal(t, "[!]", output.WarningSymbol())
	assert.Equal(t, "[x]", output.ErrorSymbol())
	assert.Equal(t, "[i]", output.InfoSymbol())

	output.SetASCIISymbols(false)
	assert.Equal(t, "✔", output.SuccessSymbol())
}

func TestMessages_useASCIIFallback(t *testing.T) {
	output.SetASCIISymbols(true)
	t.Cleanup(func() { output.SetASCIISymbols(false) })

	var out bytes.Buffer
	output.Success(&out, "done %d", 1)
	output.Warning(&out, "careful")
	output.Error(&out, "failed")
	output.Info(&out, "note")

	assert.Equal(t, "[ok] done 1\n[!] careful\n[x] failed\n[i] note\n", out.String())
}
