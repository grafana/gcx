package faro_test

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/providers/faro"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func toTypedObjs(apps []faro.FaroApp) []adapter.TypedObject[faro.FaroApp] {
	objs := make([]adapter.TypedObject[faro.FaroApp], len(apps))
	for i, app := range apps {
		objs[i] = adapter.TypedObject[faro.FaroApp]{Spec: app}
	}
	return objs
}

// cellSep splits tabwriter output into cells. The plain renderer pads with two
// spaces, so a two-space run is a column boundary while the single spaces
// inside a joined cell ("a, b") are not.
var cellSep = regexp.MustCompile(`\s{2,}`)

// tableCells parses plain table output into ordered cells per line. Tests
// compare whole rows so a column inserted at the wrong index fails.
func tableCells(output string) [][]string {
	var rows [][]string
	for line := range strings.SplitSeq(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rows = append(rows, cellSep.Split(line, -1))
	}
	return rows
}

func TestAppTable_Encode(t *testing.T) {
	runtime := "android-native"
	tests := []struct {
		name     string
		wide     bool
		apps     []faro.FaroApp
		wantCols []string
		wantRows [][]string
	}{
		{
			name: "standard columns",
			wide: false,
			apps: []faro.FaroApp{
				{
					ID:                 "42",
					Name:               "my-app",
					AppKey:             "abc123",
					CollectEndpointURL: "https://faro.example.com/collect/abc123",
				},
			},
			wantCols: []string{"NAME", "APP KEY", "COLLECT ENDPOINT URL"},
			wantRows: [][]string{
				{"my-app-42", "abc123", "https://faro.example.com/collect/abc123"},
			},
		},
		{
			name: "wide columns include extra fields",
			wide: true,
			apps: []faro.FaroApp{
				{
					ID:                    "42",
					Name:                  "my-app",
					AppKey:                "abc123",
					CollectEndpointURL:    "https://faro.example.com/collect/abc123",
					OTLPIngestEndpointURL: "https://faro.example.com/otlp",
					AppType:               "mobile",
					Runtime:               &runtime,
					CORSOrigins:           []faro.CORSOrigin{{URL: "https://app.example.com"}},
					ExtraLogLabels:        map[string]string{"team": "frontend"},
					Settings:              &faro.FaroAppSettings{GeolocationEnabled: new(true), GeolocationLevel: "country"},
				},
			},
			wantCols: []string{"NAME", "APP KEY", "COLLECT ENDPOINT URL", "APP TYPE", "RUNTIME", "OTLP INGEST ENDPOINT URL", "CORS ORIGINS", "EXTRA LOG LABELS", "GEOLOCATION"},
			wantRows: [][]string{
				{"my-app-42", "abc123", "https://faro.example.com/collect/abc123", "mobile", "android-native", "https://faro.example.com/otlp", "https://app.example.com", "team=frontend", "country"},
			},
		},
		{
			name: "empty fields show dashes",
			wide: true,
			apps: []faro.FaroApp{
				{
					Name: "minimal-app",
				},
			},
			wantCols: []string{"NAME", "APP KEY", "COLLECT ENDPOINT URL", "APP TYPE", "RUNTIME", "OTLP INGEST ENDPOINT URL", "CORS ORIGINS", "EXTRA LOG LABELS", "GEOLOCATION"},
			// One dash per empty column, so deleting a dash branch fails here.
			wantRows: [][]string{
				{"minimal-app-", "-", "-", "-", "-", "-", "-", "-", "-"},
			},
		},
		{
			name:     "empty list shows only header",
			wide:     false,
			apps:     []faro.FaroApp{},
			wantCols: []string{"NAME", "APP KEY", "COLLECT ENDPOINT URL"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := faro.AppTable().Codec(formatName(tt.wide))
			var buf bytes.Buffer

			err := codec.Encode(&buf, toTypedObjs(tt.apps))
			require.NoError(t, err)

			rows := tableCells(buf.String())
			require.Len(t, rows, len(tt.wantRows)+1, "header plus one line per app")
			assert.Equal(t, tt.wantCols, rows[0], "column headers")
			for i, want := range tt.wantRows {
				assert.Equal(t, want, rows[i+1], "row %d cells, in column order", i)
			}
		})
	}
}

func TestAppTable_Encode_InvalidType(t *testing.T) {
	codec := faro.AppTable().Codec("table")
	var buf bytes.Buffer

	err := codec.Encode(&buf, "not a slice")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid data type for table codec")
}

func TestAppTable_Decode_Unsupported(t *testing.T) {
	codec := faro.AppTable().Codec("table")
	err := codec.Decode(nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support decoding")
}

func TestAppTable_Format(t *testing.T) {
	tests := []struct {
		name string
		wide bool
		want string
	}{
		{name: "standard", wide: false, want: "table"},
		{name: "wide", wide: true, want: "wide"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			codec := faro.AppTable().Codec(formatName(tt.wide))
			assert.Equal(t, tt.want, string(codec.Format()))
		})
	}
}

func TestProviderCommands(t *testing.T) {
	p := &faro.FaroProvider{}
	cmds := p.Commands()

	require.Len(t, cmds, 1, "expected one top-level command")
	faroCmd := cmds[0]
	assert.Equal(t, "frontend", faroCmd.Use)

	// Find the apps subcommand.
	var appsCmd *cobra.Command
	for _, c := range faroCmd.Commands() {
		if c.Use == "apps" {
			appsCmd = c
			break
		}
	}
	require.NotNil(t, appsCmd, "expected apps subcommand")
	assert.Equal(t, []string{"app"}, appsCmd.Aliases)

	// Verify expected subcommands exist.
	subCmds := make(map[string]bool)
	for _, c := range appsCmd.Commands() {
		subCmds[c.Name()] = true
	}

	expectedCmds := []string{"list", "get", "create", "update", "delete",
		"list-sourcemaps", "apply-sourcemap", "delete-sourcemap"}
	for _, name := range expectedCmds {
		assert.True(t, subCmds[name], "missing subcommand %q", name)
	}
}

func TestSessionCommandsHaveSeparateConcepts(t *testing.T) {
	p := &faro.FaroProvider{}
	cmds := p.Commands()
	require.Len(t, cmds, 1)
	faroCmd := cmds[0]

	var sessionsCmd *cobra.Command
	for _, cmd := range faroCmd.Commands() {
		if cmd.Name() == "sessions" {
			sessionsCmd = cmd
		}
	}
	require.NotNil(t, sessionsCmd)
	assert.Equal(t, []string{"session"}, sessionsCmd.Aliases)

	var sessionsGet, replayGet, recordingsList *cobra.Command
	for _, cmd := range sessionsCmd.Commands() {
		switch cmd.Name() {
		case "get":
			sessionsGet = cmd
		case "get-replay":
			replayGet = cmd
		case "list-recordings":
			recordingsList = cmd
		}
	}
	require.NotNil(t, sessionsGet, "generic session data uses frontend sessions get")
	require.NotNil(t, recordingsList, "session recordings use frontend sessions list-recordings")
	require.NotNil(t, replayGet, "an individual rrweb recording uses frontend sessions get-replay")
	legacyGet, _, err := faroCmd.Find([]string{"session", "get"})
	require.NoError(t, err)
	assert.Same(t, sessionsGet, legacyGet, "the released singular path remains an alias for generic session data")
}

func TestProviderInterface(t *testing.T) {
	p := &faro.FaroProvider{}

	assert.Equal(t, "faro", p.Name())
	assert.NotEmpty(t, p.ShortDesc())
	assert.Len(t, p.ConfigKeys(), 1)
	assert.Equal(t, "faro-api-url", p.ConfigKeys()[0].Name)
	require.NoError(t, p.Validate(nil))

	regs := p.TypedRegistrations()
	require.Len(t, regs, 1)
	assert.NotNil(t, regs[0].Schema)
	assert.NotNil(t, regs[0].Example)
	assert.NotNil(t, regs[0].Factory)
}

// formatName maps the wide flag used by these tables to the registered format
// name the codec is built for.
func formatName(wide bool) string {
	if wide {
		return "wide"
	}
	return "table"
}
