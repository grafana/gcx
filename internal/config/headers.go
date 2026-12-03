package config

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"strings"

	"golang.org/x/net/http/httpguts"
)

const GrafanaHeadersEnvVar = "GRAFANA_HEADERS"

// GrafanaHeadersFromEnv parses gateway headers without including input in errors.
func GrafanaHeadersFromEnv() (map[string]string, error) {
	raw := os.Getenv(GrafanaHeadersEnvVar)
	if IsBlankCredentialEnvironmentOverride(GrafanaHeadersEnvVar, raw) {
		return map[string]string{}, nil
	}

	headers := make(map[string]string)
	for i, spec := range strings.Split(raw, ",") {
		name, value, ok := strings.Cut(spec, "=")
		if !ok {
			return nil, fmt.Errorf("%s entry %d must use Name=Value format", GrafanaHeadersEnvVar, i+1)
		}
		name = http.CanonicalHeaderKey(strings.Trim(name, " \t"))
		if _, duplicate := headers[name]; duplicate {
			return nil, fmt.Errorf("%s entry %d repeats a header name", GrafanaHeadersEnvVar, i+1)
		}
		headers[name] = strings.Trim(value, " \t")
	}
	if err := ValidateHeaders(headers, ""); err != nil {
		return nil, fmt.Errorf("invalid %s: %w", GrafanaHeadersEnvVar, err)
	}
	return headers, nil
}

// MergeGrafanaHeaders overlays environment values by case-insensitive HTTP
// header name without changing the stored map or its spelling on disk.
func MergeGrafanaHeaders(stored, env map[string]string) map[string]string {
	if len(env) == 0 {
		return maps.Clone(stored)
	}
	merged := make(map[string]string, len(stored)+len(env))
	for name, value := range stored {
		if _, overridden := env[http.CanonicalHeaderKey(name)]; !overridden {
			merged[name] = value
		}
	}
	maps.Copy(merged, env)
	return merged
}

// GrafanaHeaderDestinationsMatch reports whether stored gateway credentials
// may be reused. Server and proxy paths are part of the config binding.
func GrafanaHeaderDestinationsMatch(stored, effective *GrafanaConfig) bool {
	if stored == nil || effective == nil {
		return false
	}
	server := normalizeCredentialURL(stored.Server, "")
	return server != "" && server == normalizeCredentialURL(effective.Server, "") &&
		normalizeCredentialURL(stored.ProxyEndpoint, "") == normalizeCredentialURL(effective.ProxyEndpoint, "")
}

// RequestHeaders returns the selected headers for HTTP requests. The runtime
// overlay is kept out of the serialized config, including raw config view.
func (grafana GrafanaConfig) RequestHeaders() map[string]string {
	if grafana.runtimeHeaders != nil {
		return grafana.runtimeHeaders
	}
	return grafana.Headers
}

// ValidateHeaders rejects invalid HTTP fields, ambiguous case variants, and
// attempts to override Grafana authentication. Error messages omit raw input.
func ValidateHeaders(headers map[string]string, contextName string) error {
	seen := make(map[string]bool, len(headers))
	for name, value := range headers {
		key := strings.ToLower(name)
		switch {
		case name == "":
			return headerValidationError(contextName, "header names must not be empty",
				"Remove the empty header name from stacks.<name>.grafana.headers")
		case key == "authorization":
			return headerValidationError(contextName, "Authorization header must not be set in headers",
				"Remove the Authorization header from stacks.<name>.grafana.headers",
				"Configure authentication with the dedicated grafana fields (token, oauth-token, or user/password)")
		case strings.ContainsAny(name, "\r\n") || strings.ContainsAny(value, "\r\n"):
			return headerValidationError(contextName, "header names and values must not contain newline characters",
				"Remove newline characters from header names and values in stacks.<name>.grafana.headers")
		case !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(value):
			return headerValidationError(contextName, "header names and values must use valid HTTP field characters")
		case seen[key]:
			return headerValidationError(contextName, "header names must be unique ignoring case")
		}
		seen[key] = true
	}
	return nil
}

func headerValidationError(contextName, message string, suggestions ...string) error {
	if contextName == "" {
		// Flag and environment inputs have no position in the YAML source.
		return errors.New(message)
	}
	return ValidationError{
		Path:              fmt.Sprintf("$.stacks.'%s'.grafana.headers", contextName),
		Message:           message,
		Suggestions:       suggestions,
		omitSourceExcerpt: true,
	}
}
