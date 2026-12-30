package faro_test

import (
	"bytes"
	"testing"

	"github.com/grafana/gcx/internal/providers/faro"
	"github.com/grafana/gcx/internal/testutils"
	"github.com/stretchr/testify/require"
)

// goldenApps covers both a fully populated app and one that leaves every
// optional field empty, so the golden pins the dash placeholders too.
func goldenApps() []faro.FaroApp {
	runtime := "android-native"
	return []faro.FaroApp{
		{
			ID:                    "42",
			AppType:               "mobile",
			Runtime:               &runtime,
			Name:                  "my-app",
			AppKey:                "abc123",
			CollectEndpointURL:    "https://faro.example.com/collect/abc123",
			OTLPIngestEndpointURL: "https://faro.example.com/otlp",
			CORSOrigins:           []faro.CORSOrigin{{URL: "https://app.example.com"}},
			ExtraLogLabels:        map[string]string{"team": "frontend"},
			Settings:              &faro.FaroAppSettings{GeolocationEnabled: new(true), GeolocationLevel: "country"},
		},
		{
			ID:   "7",
			Name: "minimal-app",
		},
	}
}

func TestAppTableGolden(t *testing.T) {
	for _, name := range []string{"table", "wide"} {
		t.Run(name, func(t *testing.T) {
			codec := faro.AppTable().Codec(name)

			var buf bytes.Buffer
			require.NoError(t, codec.Encode(&buf, toTypedObjs(goldenApps())))

			testutils.Golden(t, "apps_"+name, buf.String())
		})
	}
	testutils.AssertWideColumnsInJSON(t, faro.AppTable(), toTypedObjs(goldenApps())[0], map[string]bool{
		"name":                     true,
		"app_key":                  true,
		"collect_endpoint_url":     true,
		"app_type":                 true,
		"runtime":                  true,
		"otlp_ingest_endpoint_url": true,
		"cors_origins":             true,
		"extra_log_labels":         true,
		"geolocation":              true,
	})
}

func TestAppTableGoldenEmpty(t *testing.T) {
	codec := faro.AppTable().Codec("table")

	var buf bytes.Buffer
	require.NoError(t, codec.Encode(&buf, toTypedObjs(nil)))

	testutils.Golden(t, "apps_table_empty", buf.String())
}

func TestSourcemapTableGolden(t *testing.T) {
	testutils.AssertTableGolden(t, faro.SourcemapTable(), faro.SourcemapBundle{
		ID: "bundle-2", Created: "2026-09-01T12:00:00Z", Updated: "2026-09-02T12:00:00Z",
	}, "text")
}
