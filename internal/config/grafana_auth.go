package config

import (
	"fmt"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/credentials"
	"github.com/grafana/gcx/internal/telemetry/capture"
)

type grafanaAuthMode uint8

const (
	grafanaAuthUnknown grafanaAuthMode = iota
	grafanaAuthOAuth
	grafanaAuthToken
	grafanaAuthBasic
	grafanaAuthMTLS
	grafanaAuthExec
)

func (mode grafanaAuthMode) String() string {
	switch mode {
	case grafanaAuthOAuth:
		return "oauth"
	case grafanaAuthToken:
		return "token"
	case grafanaAuthBasic:
		return "basic"
	case grafanaAuthMTLS:
		return "mtls"
	case grafanaAuthExec:
		return "exec"
	default:
		return "unknown"
	}
}

type grafanaAuthSelection struct {
	mode     grafanaAuthMode
	explicit bool
}

// selectGrafanaAuth is the sole authority for choosing Grafana HTTP auth.
// Explicit auth-method values win over stale fields. Legacy configs retain the
// transport's historical OAuth > token > Basic > mTLS/anonymous precedence,
// while rejection evidence keeps a cleared higher-priority credential from
// silently degrading to a lower-priority one.
func selectGrafanaAuth(grafana *GrafanaConfig, stack *StackConfig, contextName string) (grafanaAuthSelection, error) {
	if grafana == nil {
		return grafanaAuthSelection{mode: grafanaAuthUnknown}, nil
	}

	explicit := strings.TrimSpace(grafana.AuthMethod)
	if explicit != "" {
		switch strings.ToLower(explicit) {
		case "oauth":
			return grafanaAuthSelection{mode: grafanaAuthOAuth, explicit: true}, nil
		case "token":
			return grafanaAuthSelection{mode: grafanaAuthToken, explicit: true}, nil
		case "basic":
			return grafanaAuthSelection{mode: grafanaAuthBasic, explicit: true}, nil
		case "mtls":
			return grafanaAuthSelection{mode: grafanaAuthMTLS, explicit: true}, nil
		case "exec":
			return grafanaAuthSelection{mode: grafanaAuthExec, explicit: true}, nil
		default:
			return grafanaAuthSelection{}, ValidationError{
				Path:    fmt.Sprintf("$.stacks.'%s'.grafana.auth-method", contextName),
				Message: fmt.Sprintf("unsupported auth-method %q", explicit),
				Suggestions: []string{
					"Use one of: oauth, token, basic, mtls, exec",
					"Or remove auth-method to use legacy credential inference",
				},
			}
		}
	}

	if hasCredentialRejection(stack, credentials.FieldOAuthToken, credentials.FieldOAuthRefreshToken) ||
		grafana.ProxyEndpoint != "" || grafana.OAuthToken != "" || grafana.OAuthRefreshToken != "" {
		return grafanaAuthSelection{mode: grafanaAuthOAuth}, nil
	}
	if hasCredentialRejection(stack, credentials.FieldGrafanaToken) || grafana.APIToken != "" {
		return grafanaAuthSelection{mode: grafanaAuthToken}, nil
	}
	if hasCredentialRejection(stack, credentials.FieldGrafanaPassword) || grafana.User != "" || grafana.Password != "" {
		return grafanaAuthSelection{mode: grafanaAuthBasic}, nil
	}
	if hasTLSClientCertificate(grafana.TLS) || hasTLSClientPrivateKey(grafana.TLS) {
		return grafanaAuthSelection{mode: grafanaAuthMTLS}, nil
	}
	return grafanaAuthSelection{mode: grafanaAuthUnknown}, nil
}

// grafanaAuthMethodAnonymous is the telemetry label for a valid selection
// with no credential material: requests would go to Grafana unauthenticated.
// It is deliberately not a grafanaAuthMode — the selector keeps returning
// grafanaAuthUnknown for this state — because only telemetry needs to tell
// "no credentials" apart from "could not classify".
const grafanaAuthMethodAnonymous = "anonymous"

// selectGrafanaAuth returns the runtime auth selection for this resolved
// context. A non-blank GRAFANA_TOKEN is explicit invocation intent and must win
// over a persisted auth-method from another mode. The marker lives only on the
// resolved Context, so this derived selector can never be serialized back into
// the stack's auth-method field.
// The selection's explicit flag follows the persisted auth-method to preserve
// its TLS policy even when the runtime token selects a different mode.
//
// Every decided selection is also recorded for the anonymous usage event here
// rather than in any one consumer, because this method is the single authority
// they all share: Context.Validate on the load path, and
// validatedGrafanaAuthSelection on every transport build. Recording before
// credential validation is deliberate — a selected method whose credential
// turns out invalid still reports the method, which is exactly the failure the
// signal exists to show. The usage-event builder clamps the label to its wire
// allowlist on the way out.
func (context *Context) selectGrafanaAuth() (grafanaAuthSelection, error) {
	if context != nil && context.runtimeSecretOverrides[credentials.FieldGrafanaToken] {
		selection := grafanaAuthSelection{mode: grafanaAuthToken, explicit: context.Grafana != nil && strings.TrimSpace(context.Grafana.AuthMethod) != ""}
		capture.SetGrafanaAuthMethod(grafanaAuthMethodLabel(context.Grafana, selection, nil))
		return selection, nil
	}
	if context == nil {
		return grafanaAuthSelection{mode: grafanaAuthUnknown}, nil
	}
	selection, err := selectGrafanaAuth(context.Grafana, context.StackEntry, context.stackName())
	capture.SetGrafanaAuthMethod(grafanaAuthMethodLabel(context.Grafana, selection, err))
	return selection, err
}

// grafanaAuthMethodLabel is the single derivation from a selection to its
// telemetry label, so a policy change cannot reach one capture write in this
// file and miss another. "" is the one state that is not a decision: a context
// with no Grafana block selected nothing, and recording it would erase a
// decision an earlier load made. Absent and wholly empty are the same state,
// because the tolerant load path replaces a nil block with an empty one
// (PrepareForEnvParse) — Context.Validate guards the pair the same way. An
// unsupported auth-method IS a decision, "unknown", and a valid selection with
// no credential material is "anonymous".
func grafanaAuthMethodLabel(grafana *GrafanaConfig, selection grafanaAuthSelection, err error) string {
	switch {
	case grafana == nil || grafana.IsEmpty():
		return ""
	case err != nil:
		return grafanaAuthUnknown.String()
	case selection.mode == grafanaAuthUnknown:
		return grafanaAuthMethodAnonymous
	default:
		return selection.mode.String()
	}
}

// EffectiveGrafanaAuthMethod returns the validated auth mode selected for this
// context. A non-blank runtime GRAFANA_TOKEN wins for this invocation; otherwise
// explicit auth-method values are authoritative, and an empty method uses legacy
// inference with credential-rejection evidence included in precedence. It fails
// on a rejected credential or missing selected-mode material, so consumers that
// cannot reuse ToRESTConfig can safely dispatch on its result.
func (context *Context) EffectiveGrafanaAuthMethod() (string, error) {
	selection, err := context.validatedGrafanaAuthSelection()
	if err != nil {
		return "", err
	}
	return selection.mode.String(), nil
}

// EffectiveGrafanaTLS returns a deep-cloned TLS view authorized by the same
// validated auth selection as EffectiveGrafanaAuthMethod. Explicit non-mTLS
// methods strip stale client identity while preserving server trust settings.
// Callers may resolve file-backed settings or otherwise mutate the result
// without changing the loaded configuration.
func (context *Context) EffectiveGrafanaTLS() (*TLS, error) {
	selection, err := context.validatedGrafanaAuthSelection()
	if err != nil {
		return nil, err
	}
	return context.Grafana.tlsForSelectedAuth(selection), nil
}

func (context *Context) validatedGrafanaAuthSelection() (grafanaAuthSelection, error) {
	if context == nil {
		return grafanaAuthSelection{}, ValidationError{
			Path:    "$.contexts",
			Message: "context is required",
		}
	}
	if context.Grafana == nil {
		return grafanaAuthSelection{}, ValidationError{
			Path:    fmt.Sprintf("$.contexts.'%s'", context.Name),
			Message: "context references no stack with grafana config",
		}
	}
	selection, err := context.selectGrafanaAuth()
	if err != nil {
		return grafanaAuthSelection{}, err
	}
	if err := context.grafanaCredentialRejectionForMode(selection.mode); err != nil {
		return grafanaAuthSelection{}, err
	}
	if err := context.Grafana.validateSelectedAuth(selection, context.stackName()); err != nil {
		return grafanaAuthSelection{}, err
	}
	return selection, nil
}

func hasCredentialRejection(stack *StackConfig, fields ...credentials.Field) bool {
	if stack == nil {
		return false
	}
	for _, field := range fields {
		if _, ok := stack.credentialRejections[field]; ok {
			return true
		}
	}
	return false
}

func hasTLSClientCertificate(tlsConfig *TLS) bool {
	return tlsConfig != nil && (len(tlsConfig.CertData) > 0 || strings.TrimSpace(tlsConfig.CertFile) != "")
}

func hasTLSClientPrivateKey(tlsConfig *TLS) bool {
	return tlsConfig != nil && (len(tlsConfig.KeyData) > 0 || strings.TrimSpace(tlsConfig.KeyFile) != "")
}

// tlsForSelectedAuth returns the transport TLS view authorized by selection.
// Explicit non-mTLS modes ignore stale client identity while retaining server
// trust settings. Legacy empty-method configs retain their historical ability
// to combine HTTP authentication with a client certificate.
func (grafana GrafanaConfig) tlsForSelectedAuth(selection grafanaAuthSelection) *TLS {
	if grafana.TLS == nil {
		return nil
	}
	if selection.explicit && selection.mode != grafanaAuthMTLS {
		return grafana.TLS.ServerTrustOnly()
	}
	return grafana.TLS.clone()
}

func (grafana GrafanaConfig) validateExec(contextName string) error {
	base := fmt.Sprintf("$.stacks.'%s'.grafana.exec", contextName)
	if grafana.Exec == nil || strings.TrimSpace(grafana.Exec.Command) == "" {
		return ValidationError{
			Path:    base + ".command",
			Message: `auth-method "exec" requires a non-empty exec.command`,
			Suggestions: []string{
				fmt.Sprintf("Set stacks.%s.grafana.exec.command to the credential helper executable", contextName),
				"Or choose another auth-method",
			},
		}
	}
	switch grafana.Exec.InteractiveMode {
	case "", "Never", "IfAvailable", "Always":
	default:
		return ValidationError{
			Path:    base + ".interactive-mode",
			Message: fmt.Sprintf("unsupported exec.interactive-mode %q", grafana.Exec.InteractiveMode),
			Suggestions: []string{
				"Use one of: Never, IfAvailable, Always",
				"Or remove interactive-mode to use IfAvailable",
			},
		}
	}
	for i, e := range grafana.Exec.Env {
		if strings.TrimSpace(e.Name) == "" || strings.Contains(e.Name, "=") {
			return ValidationError{
				Path:    fmt.Sprintf("%s.env[%d].name", base, i),
				Message: "exec.env names must be non-empty and must not contain '='",
				Suggestions: []string{
					"Use a plain variable name such as MY_VAR",
				},
			}
		}
	}
	return nil
}

func (tlsConfig *TLS) clone() *TLS {
	if tlsConfig == nil {
		return nil
	}
	selected := *tlsConfig
	selected.CertData = slices.Clone(tlsConfig.CertData)
	selected.KeyData = slices.Clone(tlsConfig.KeyData)
	selected.CAData = slices.Clone(tlsConfig.CAData)
	selected.NextProtos = slices.Clone(tlsConfig.NextProtos)
	selected.credentialCertFile.contents = slices.Clone(tlsConfig.credentialCertFile.contents)
	selected.credentialKeyFile.contents = slices.Clone(tlsConfig.credentialKeyFile.contents)
	selected.credentialCAFile.contents = slices.Clone(tlsConfig.credentialCAFile.contents)
	return &selected
}

// ServerTrustOnly returns a deep clone containing TLS server-trust settings
// but no client certificate or private key. It is intended for pre-auth probes
// and other flows that have explicitly selected a non-mTLS authentication
// method before a fully resolved Context exists.
func (tlsConfig *TLS) ServerTrustOnly() *TLS {
	selected := tlsConfig.clone()
	if selected == nil {
		return nil
	}
	selected.CertFile = ""
	selected.KeyFile = ""
	selected.CertData = nil
	selected.KeyData = nil
	selected.credentialCertFile = tlsFileSnapshot{}
	selected.credentialKeyFile = tlsFileSnapshot{}
	return selected
}

func (grafana GrafanaConfig) validateSelectedAuth(selection grafanaAuthSelection, contextName string) error {
	path := fmt.Sprintf("$.stacks.'%s'.grafana.auth-method", contextName)
	if selection.mode == grafanaAuthUnknown && grafana.Exec != nil {
		return ValidationError{
			Path:    path,
			Message: `exec config requires explicit auth-method: "exec"`,
			Suggestions: []string{
				fmt.Sprintf(`Set stacks.%s.grafana.auth-method to "exec"`, contextName),
				"Or remove the exec block",
			},
		}
	}
	switch selection.mode {
	case grafanaAuthExec:
		return grafana.validateExec(contextName)
	case grafanaAuthOAuth:
		if strings.TrimSpace(grafana.ProxyEndpoint) == "" ||
			(strings.TrimSpace(grafana.OAuthToken) == "" && strings.TrimSpace(grafana.OAuthRefreshToken) == "") {
			return ValidationError{
				Path:    path,
				Message: `OAuth authentication requires proxy-endpoint and at least one of oauth-token or oauth-refresh-token`,
				Suggestions: []string{
					"Run `gcx login --oauth` to complete the OAuth flow",
					"Or remove partial OAuth fields and choose another auth-method",
				},
			}
		}
	case grafanaAuthToken:
		if strings.TrimSpace(grafana.APIToken) == "" {
			return ValidationError{
				Path:    path,
				Message: `auth-method "token" requires a non-empty Grafana service-account token`,
				Suggestions: []string{
					"Set GRAFANA_TOKEN for this command",
					"Or run `gcx login --token <token>` to replace the stored credential",
				},
			}
		}
	case grafanaAuthBasic:
		missingUser := strings.TrimSpace(grafana.User) == ""
		missingPassword := selection.explicit && strings.TrimSpace(grafana.Password) == ""
		if missingUser || missingPassword {
			message := `Basic authentication requires a non-empty user`
			if selection.explicit {
				message = `auth-method "basic" requires a non-empty user and password`
			}
			return ValidationError{
				Path:    path,
				Message: message,
				Suggestions: []string{
					"Set both GRAFANA_USER and GRAFANA_PASSWORD",
					"Or choose token, oauth, mtls, or exec authentication",
				},
			}
		}
	case grafanaAuthMTLS:
		if !hasTLSClientCertificate(grafana.TLS) || !hasTLSClientPrivateKey(grafana.TLS) {
			return ValidationError{
				Path:    path,
				Message: `auth-method "mtls" requires both a TLS client certificate and private key for this invocation; set GRAFANA_TLS_CERT_FILE and GRAFANA_TLS_KEY_FILE or persist both paths in the selected config`,
				Suggestions: []string{
					"Set both GRAFANA_TLS_CERT_FILE and GRAFANA_TLS_KEY_FILE for this command",
					fmt.Sprintf("Or persist stacks.%s.grafana.tls.cert-file and key-file in the selected config", contextName),
				},
			}
		}
	}
	return nil
}
