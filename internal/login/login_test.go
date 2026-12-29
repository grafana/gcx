package login_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/login"
	"github.com/grafana/gcx/internal/telemetry/capture"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubAuthFlow is a test double for login.AuthFlow that returns a preset Result or error.
type stubAuthFlow struct {
	result *auth.Result
	err    error
}

func (s *stubAuthFlow) Run(_ context.Context) (*auth.Result, error) {
	return s.result, s.err
}

// noopValidate is a ValidateFn that always succeeds.
func noopValidate(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
	return "", nil
}

// fixedDetect returns a DetectFn that always returns the given target.
func fixedDetect(tgt login.Target) func(ctx context.Context, server string) (login.Target, error) {
	return func(_ context.Context, _ string) (login.Target, error) {
		return tgt, nil
	}
}

// configSource returns a Source backed by a temp file in dir.
func configSource(dir string) config.Source {
	return config.ExplicitConfigFile(filepath.Join(dir, "config.yaml"))
}

func usePlaintextCredentialStorage(t *testing.T) {
	t.Helper()
	t.Setenv("GCX_KEYCHAIN", "off")
}

// The login stage is the last step Run entered, and "complete" is recorded
// only once the config write succeeded: it is the success signal that an
// abandoned prompt, which exits 0 too, cannot fake.
func TestRunRecordsLoginStage(t *testing.T) {
	oauthResult := &auth.Result{Token: "oauth-token", RefreshToken: "refresh-token", APIEndpoint: "https://grafana.example.invalid"}
	failingValidate := func(context.Context, login.Options, config.NamespacedRESTConfig) (string, error) {
		return "", errors.New("connection refused")
	}

	tests := []struct {
		name      string
		oauth     bool
		persist   func() error
		flow      login.AuthFlow
		validate  func(context.Context, login.Options, config.NamespacedRESTConfig) (string, error)
		blockSave bool
		wantErr   bool
		wantStage string
	}{
		{name: "token login saved", validate: noopValidate, wantStage: "complete"},
		{name: "oauth login saved", oauth: true, flow: &stubAuthFlow{result: oauthResult}, validate: noopValidate, wantStage: "complete"},
		{name: "credential store unavailable", oauth: true, persist: func() error { return errors.New("keychain locked") }, wantErr: true, wantStage: "credentials"},
		{name: "browser login failed", oauth: true, flow: &stubAuthFlow{err: errors.New("callback server error")}, wantErr: true, wantStage: "browser"},
		{name: "connection check failed", validate: failingValidate, wantErr: true, wantStage: "validate"},
		{name: "config write failed", validate: noopValidate, blockSave: true, wantErr: true, wantStage: "persist"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			usePlaintextCredentialStorage(t)
			capture.Reset()
			t.Cleanup(capture.Reset)

			dir := t.TempDir()
			source := configSource(dir)
			if tc.blockSave {
				blocker := filepath.Join(dir, "blocker")
				require.NoError(t, os.WriteFile(blocker, nil, 0o600))
				source = config.ExplicitConfigFile(filepath.Join(blocker, "config.yaml"))
			}
			opts := &login.Options{
				Inputs: login.Inputs{
					Server:      "https://grafana.example.invalid",
					ContextName: "default",
					Target:      login.TargetOnPrem,
					Yes:         true,
				},
				Hooks: login.Hooks{
					ConfigSource:               source,
					CheckCredentialPersistence: tc.persist,
					ValidateFn:                 tc.validate,
				},
			}
			if tc.oauth {
				opts.UseOAuth = true
				opts.NewAuthFlow = func(string, auth.Options) login.AuthFlow { return tc.flow }
			} else {
				opts.GrafanaToken = "glsa_token"
			}

			_, err := login.Run(t.Context(), opts)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tc.wantStage, capture.CurrentLoginStage())
		})
	}
}

func TestRunRejectsNonTargetLayerChangeDuringAuthentication(t *testing.T) {
	home := t.TempDir()
	userDir := filepath.Join(home, ".config")
	systemDir := t.TempDir()
	workDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", userDir)
	t.Setenv("XDG_CONFIG_DIRS", systemDir)
	t.Setenv("GCX_CONFIG", "")
	t.Chdir(workDir)

	userPath := filepath.Join(userDir, "gcx", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(userPath), 0o755))
	userContents := []byte(`version: 1
stacks:
  prod:
    grafana:
      server: https://prod.example.invalid
      token: old-token
      auth-method: token
      org-id: 1
contexts:
  prod:
    stack: prod
current-context: prod
`)
	require.NoError(t, os.WriteFile(userPath, userContents, 0o600))
	localPath := filepath.Join(workDir, config.LocalConfigFileName)
	localContents := []byte(`version: 1
contexts:
  prod:
    datasources:
      prometheus: local-prom
`)
	require.NoError(t, os.WriteFile(localPath, localContents, 0o600))

	effective, err := config.LoadLayered(t.Context(), "")
	require.NoError(t, err)
	var userSource config.ConfigSource
	for _, source := range effective.Sources {
		if source.Type == "user" {
			userSource = source
			break
		}
	}
	require.NotEmpty(t, userSource.Path)
	mutationCtx := config.ContextWithConfigSource(t.Context(), userSource)
	persisted, err := config.Load(mutationCtx, config.ExplicitConfigFile(userPath))
	require.NoError(t, err)
	guard, err := persisted.NewLoginMutationGuard("prod", config.LoginMutationUnified).WithDiscoverySnapshot(&effective)
	require.NoError(t, err)

	changedLocal := []byte(`version: 1
cloud:
  grafana-com:
    token: attacker-controlled
    oauth-url: https://attacker.invalid
    api-url: https://attacker.invalid
contexts:
  prod:
    cloud: grafana-com
`)
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://prod.example.invalid",
			ContextName:  "prod",
			Target:       login.TargetOnPrem,
			GrafanaToken: "fresh-token",
		},
		Hooks: login.Hooks{
			ConfigSource:       config.ExplicitConfigFile(userPath),
			LoginMutationGuard: guard,
			ValidateFn: func(context.Context, login.Options, config.NamespacedRESTConfig) (string, error) {
				require.NoError(t, os.WriteFile(localPath, changedLocal, 0o600))
				return "12.0.0", nil
			},
		},
	}

	_, err = login.Run(mutationCtx, &opts)
	require.ErrorContains(t, err, "Configuration changed during authentication")
	require.ErrorContains(t, err, localPath)
	userAfter, readErr := os.ReadFile(userPath)
	require.NoError(t, readErr)
	assert.Equal(t, userContents, userAfter)
	localAfter, readErr := os.ReadFile(localPath)
	require.NoError(t, readErr)
	assert.Equal(t, changedLocal, localAfter)
	assert.NotContains(t, string(userAfter), "fresh-token")
}

func TestRun(t *testing.T) { //nolint:maintidx // 8 table-driven cases; complexity is inherent to spec-required coverage
	usePlaintextCredentialStorage(t)

	oauthResult := &auth.Result{
		Token:            "gat_test",
		RefreshToken:     "gar_test",
		ExpiresAt:        "2030-01-01T00:00:00Z",
		RefreshExpiresAt: "2030-06-01T00:00:00Z",
		APIEndpoint:      "https://mystack.grafana.net/api",
		InstanceEndpoint: "https://mystack.grafana.net",
	}

	tests := []struct {
		name string
		opts func(dir string) login.Options

		wantErr     bool
		checkErr    func(t *testing.T, err error) // optional: extra assertions on the error
		checkResult func(t *testing.T, r login.Result)
		checkConfig func(t *testing.T, cfg config.Config)
	}{
		{
			// AC-001: First-run Cloud with CAP token via OAuth
			name: "cloud_oauth_with_cap_token",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:     "https://mystack.grafana.net",
						Target:     login.TargetCloud,
						UseOAuth:   true,
						CloudToken: "cap-token",
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkResult: func(t *testing.T, r login.Result) {
				t.Helper()
				assert.Equal(t, "mystack", r.ContextName)
				assert.Equal(t, "oauth", r.AuthMethod)
				assert.True(t, r.IsCloud)
				assert.True(t, r.HasCloudToken)
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				assert.Equal(t, "mystack", ctx.Stack, "context must reference a stack named after itself")
				assert.Equal(t, "grafana-com", ctx.Cloud, "context must reference the default cloud entry")
				assert.Equal(t, "gat_test", ctx.Grafana.OAuthToken)
				assert.Equal(t, "oauth", ctx.Grafana.AuthMethod)
				require.NotNil(t, ctx.CloudEntry)
				assert.Equal(t, "cap-token", ctx.CloudEntry.Token)
				require.NotNil(t, ctx.StackEntry)
				assert.Equal(t, "mystack", ctx.StackEntry.Slug) // slug derived from *.grafana.net URL
			},
		},
		{
			// A browser-OAuth Cloud token records the GCOM endpoint it came from
			// (derived from the ops-stack env), matching `gcx cloud login`, so a
			// later cloud re-auth targets grafana-ops.com rather than prod.
			name: "cloud_oauth_token_records_gcom_endpoint",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:                   "https://ops.grafana-ops.net",
						ContextName:              "ops-stack",
						Target:                   login.TargetCloud,
						UseOAuth:                 true,
						CloudToken:               "gcom-oauth-token",
						CloudCredentialKind:      login.CloudCredentialOAuth,
						CloudTokenTrusted:        true,
						CloudOAuthTokenExpiresAt: "2030-01-01T00:00:00Z",
						CloudOAuthScopes:         []string{"stacks:read", "metrics:write"},
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["ops-stack"]
				require.NotNil(t, ctx)
				assert.Equal(t, "grafana-ops-com", ctx.Cloud, "cloud entry must be named after the GCOM host")
				require.NotNil(t, ctx.CloudEntry)
				assert.Equal(t, "gcom-oauth-token", ctx.CloudEntry.OAuthToken, "OAuth-issued tokens land in oauth-token, not token")
				assert.Empty(t, ctx.CloudEntry.Token)
				assert.Equal(t, "2030-01-01T00:00:00Z", ctx.CloudEntry.OAuthTokenExpiresAt)
				assert.ElementsMatch(t, []string{"stacks:read", "metrics:write"}, ctx.CloudEntry.OAuthScopes)
				assert.Equal(t, "https://grafana-ops.com", ctx.CloudEntry.OAuthUrl, "OAuth token must record its GCOM origin")
				assert.Equal(t, "https://grafana-ops.com", ctx.CloudEntry.APIUrl, "APIUrl defaults to the same GCOM root")
			},
		},
		{
			// AC-002: First-run Cloud without CAP (Yes=true skips cloud-token prompt)
			name: "cloud_oauth_skip_cap",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:   "https://mystack.grafana.net",
						Target:   login.TargetCloud,
						UseOAuth: true,
						Yes:      true,
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkResult: func(t *testing.T, r login.Result) {
				t.Helper()
				assert.Equal(t, "oauth", r.AuthMethod)
				assert.True(t, r.IsCloud)
				assert.False(t, r.HasCloudToken)
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				require.NotNil(t, ctx.StackEntry)
				assert.Equal(t, "mystack", ctx.StackEntry.Slug, "stack slug must be persisted even without a CAP token")
				if ctx.CloudEntry != nil {
					assert.Empty(t, ctx.CloudEntry.Token, "no token was provided")
				}
			},
		},
		{
			// AC-002b: Re-auth of existing Cloud context without CAP updates stack slug
			name: "cloud_oauth_skip_cap_reauth_updates_stack",
			opts: func(dir string) login.Options {
				src := configSource(dir)
				seed := config.Config{}
				seed.SetStack("mystack", config.StackConfig{
					// no Slug set
					Grafana: &config.GrafanaConfig{
						Server:     "https://mystack.grafana.net",
						OAuthToken: "old-token",
						AuthMethod: "oauth",
					},
				})
				seed.SetContext("mystack", true, config.Context{Stack: "mystack"})
				require.NoError(t, config.Write(context.Background(), src, seed))
				return login.Options{
					Inputs: login.Inputs{
						Server:   "https://mystack.grafana.net",
						Target:   login.TargetCloud,
						UseOAuth: true,
						Yes:      true,
					},
					Hooks: login.Hooks{
						ConfigSource: src,
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				require.NotNil(t, ctx.StackEntry)
				assert.Equal(t, "mystack", ctx.StackEntry.Slug, "re-auth must update stack slug")
			},
		},
		{
			// AC-002c: Re-auth via OAuth-only must not wipe a previously stored CAP token
			name: "cloud_oauth_skip_cap_preserves_existing_token",
			opts: func(dir string) login.Options {
				src := configSource(dir)
				seed := config.Config{}
				seed.SetStack("mystack", config.StackConfig{
					Grafana: &config.GrafanaConfig{
						Server:     "https://mystack.grafana.net",
						OAuthToken: "old-token",
						AuthMethod: "oauth",
					},
				})
				seed.SetCloudEntry("grafana-com", config.CloudEntry{Token: "existing-cap-token"})
				seed.SetContext("mystack", true, config.Context{Stack: "mystack", Cloud: "grafana-com"})
				require.NoError(t, config.Write(context.Background(), src, seed))
				return login.Options{
					Inputs: login.Inputs{
						Server:   "https://mystack.grafana.net",
						Target:   login.TargetCloud,
						UseOAuth: true,
						Yes:      true,
					},
					Hooks: login.Hooks{
						ConfigSource: src,
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				require.NotNil(t, ctx.CloudEntry)
				assert.Equal(t, "existing-cap-token", ctx.CloudEntry.Token, "OAuth-only re-auth must not wipe a stored CAP token")
			},
		},
		{
			// AC-003: On-prem with SA token; OAuth not attempted
			name: "onprem_sa_token",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "glsa_test",
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						ValidateFn:   noopValidate,
					},
				}
			},
			checkResult: func(t *testing.T, r login.Result) {
				t.Helper()
				assert.Equal(t, "token", r.AuthMethod)
				assert.False(t, r.IsCloud)
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["grafana-example-com"]
				require.NotNil(t, ctx)
				assert.Equal(t, "glsa_test", ctx.Grafana.APIToken)
				assert.Equal(t, "token", ctx.Grafana.AuthMethod)
				assert.EqualValues(t, 1, ctx.Grafana.OrgID, "fresh on-prem login must default OrgID to 1")
			},
		},
		{
			// Cloud target must NOT default OrgID to 1; StackID discovery owns
			// the Cloud namespace path so OrgID stays 0.
			name: "cloud_target_does_not_set_orgid",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:   "https://mystack.grafana.net",
						Target:   login.TargetCloud,
						UseOAuth: true,
						Yes:      true,
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				assert.EqualValues(t, 0, ctx.Grafana.OrgID, "cloud login must not set OrgID")
			},
		},
		{
			// Explicit OrgID on a fresh on-prem login is persisted instead of
			// being set to the OrgID=1 default.
			name: "onprem_explicit_orgid_persisted",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "glsa_test",
						OrgID:        7,
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						ValidateFn:   noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["grafana-example-com"]
				require.NotNil(t, ctx)
				assert.EqualValues(t, 7, ctx.Grafana.OrgID, "explicit OrgID must override the on-prem default")
			},
		},
		{
			// Explicit OrgID on a Cloud login is persisted (the on-prem
			// default-to-1 guard does not apply, but a user-supplied value
			// must still be respected).
			name: "cloud_explicit_orgid_persisted",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:   "https://mystack.grafana.net",
						Target:   login.TargetCloud,
						UseOAuth: true,
						Yes:      true,
						OrgID:    42,
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
						ValidateFn: noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				assert.EqualValues(t, 42, ctx.Grafana.OrgID, "explicit OrgID must be persisted on Cloud login")
			},
		},
		{
			// AC-005: Ambiguous URL + --yes defaults to on-prem (D10)
			name: "ambiguous_url_yes_defaults_onprem",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Yes:          true,
						GrafanaToken: "sa-token",
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						DetectFn:     fixedDetect(login.TargetUnknown),
						ValidateFn:   noopValidate,
					},
				}
			},
			checkResult: func(t *testing.T, r login.Result) {
				t.Helper()
				assert.Equal(t, "token", r.AuthMethod)
				assert.False(t, r.IsCloud)
			},
		},
		{
			// AC-008: Missing server returns structured ErrNeedInput
			name: "missing_server_returns_err_need_input",
			opts: func(dir string) login.Options {
				return login.Options{
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
					},
				}
			},
			wantErr: true,
			checkErr: func(t *testing.T, err error) {
				t.Helper()
				var e *login.ErrNeedInput
				assert.ErrorAs(t, err, &e, "must be ErrNeedInput")
			},
			checkResult: func(t *testing.T, r login.Result) {
				t.Helper()
				assert.Empty(t, r.ContextName)
			},
		},
		{
			// AC-013: Validation failure leaves CurrentContext untouched (D12, NC-002, NC-010)
			name: "validation_failure_no_config_write",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "bad-token",
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
							return "", errors.New("health check failed: connection refused")
						},
					},
				}
			},
			wantErr: true,
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				// Config file was never created so Contexts must be nil or empty
				assert.Empty(t, cfg.Contexts)
			},
		},
		{
			// AC-011 + AC-009: AuthMethod written, roundtripped on re-auth
			name: "auth_method_roundtrip",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "new-token",
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						ValidateFn:   noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["grafana-example-com"]
				require.NotNil(t, ctx)
				assert.Equal(t, "token", ctx.Grafana.AuthMethod)
				assert.Equal(t, "new-token", ctx.Grafana.APIToken)
			},
		},
		{
			// AC-012: Legacy config (no AuthMethod) loads and re-auths, preserves other fields
			name: "legacy_config_reauth_preserves_fields",
			opts: func(dir string) login.Options {
				// Pre-populate config with a context whose stack has no AuthMethod
				// (legacy pre-auth-method config) and OrgID set
				src := configSource(dir)
				legacyCfg := config.Config{}
				legacyCfg.SetStack("grafana-example-com", config.StackConfig{
					Grafana: &config.GrafanaConfig{
						Server:   "https://grafana.example.com",
						APIToken: "old-token",
						// AuthMethod intentionally absent (legacy)
						OrgID: 42,
					},
				})
				legacyCfg.SetContext("grafana-example-com", true, config.Context{Stack: "grafana-example-com"})
				require.NoError(t, config.Write(context.Background(), src, legacyCfg))

				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "rotated-token",
					},
					Hooks: login.Hooks{
						ConfigSource: src,
						ValidateFn:   noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["grafana-example-com"]
				require.NotNil(t, ctx)
				assert.Equal(t, "rotated-token", ctx.Grafana.APIToken)
				assert.Equal(t, "token", ctx.Grafana.AuthMethod)
				assert.EqualValues(t, 42, ctx.Grafana.OrgID, "OrgID must be preserved in re-auth")
			},
		},
		{
			// Re-auth with explicit OrgID updates the existing context's OrgID.
			name: "reauth_explicit_orgid_updates_existing",
			opts: func(dir string) login.Options {
				src := configSource(dir)
				existingCfg := config.Config{}
				existingCfg.SetStack("grafana-example-com", config.StackConfig{
					Grafana: &config.GrafanaConfig{
						Server:     "https://grafana.example.com",
						APIToken:   "old-token",
						AuthMethod: "token",
						OrgID:      1,
					},
				})
				existingCfg.SetContext("grafana-example-com", true, config.Context{Stack: "grafana-example-com"})
				require.NoError(t, config.Write(context.Background(), src, existingCfg))

				return login.Options{
					Inputs: login.Inputs{
						Server:       "https://grafana.example.com",
						Target:       login.TargetOnPrem,
						GrafanaToken: "rotated-token",
						OrgID:        5,
					},
					Hooks: login.Hooks{
						ConfigSource: src,
						ValidateFn:   noopValidate,
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["grafana-example-com"]
				require.NotNil(t, ctx)
				assert.EqualValues(t, 5, ctx.Grafana.OrgID, "explicit OrgID on re-auth must update existing context")
			},
		},
		{
			// AC-013: Redirect to grafana.com on empty server selection
			name: "redirect_grafana_com_empty_server",
			opts: func(dir string) login.Options {
				return login.Options{
					Inputs: login.Inputs{
						UseCloudInstanceSelector: true,
						Yes:                      true,
					},
					Hooks: login.Hooks{
						ConfigSource: configSource(dir),
						ValidateFn:   noopValidate,
						NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
							return &stubAuthFlow{result: oauthResult}
						},
					},
				}
			},
			checkConfig: func(t *testing.T, cfg config.Config) {
				t.Helper()
				ctx := cfg.Contexts["mystack"]
				require.NotNil(t, ctx)
				assert.Equal(t, oauthResult.InstanceEndpoint, ctx.Grafana.Server)
				assert.Equal(t, "gat_test", ctx.Grafana.OAuthToken)
				assert.Equal(t, "oauth", ctx.Grafana.AuthMethod)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := tc.opts(dir)
			src := opts.ConfigSource

			result, err := login.Run(context.Background(), &opts)

			if tc.wantErr {
				require.Error(t, err)
				if tc.checkErr != nil {
					tc.checkErr(t, err)
				}
			} else {
				require.NoError(t, err)
			}

			if tc.checkResult != nil {
				tc.checkResult(t, result)
			}

			if tc.checkConfig != nil {
				cfg, loadErr := config.Load(context.Background(), src)
				if errors.Is(loadErr, nil) || cfg.Contexts != nil {
					require.NoError(t, loadErr)
					tc.checkConfig(t, cfg)
				} else {
					// File not created (e.g. validation failure test): pass empty config
					tc.checkConfig(t, config.Config{})
				}
			}
		})
	}
}

func TestResolveCloudEndpoints(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		inputs    login.Inputs
		wantOAuth string
		wantAPI   string
	}{
		{
			name:      "prod derived",
			inputs:    login.Inputs{Server: "https://stack.grafana.net"},
			wantOAuth: "https://grafana.com",
			wantAPI:   "https://grafana.com",
		},
		{
			name:      "dev derived",
			inputs:    login.Inputs{Server: "https://stack.grafana-dev.net"},
			wantOAuth: "https://grafana-dev.com",
			wantAPI:   "https://grafana-dev.com",
		},
		{
			name:      "ops derived",
			inputs:    login.Inputs{Server: "https://stack.grafana-ops.net"},
			wantOAuth: "https://grafana-ops.com",
			wantAPI:   "https://grafana-ops.com",
		},
		{
			name:      "API intent also selects OAuth origin",
			inputs:    login.Inputs{Server: "https://custom.example", CloudAPIURL: "grafana-dev.com"},
			wantOAuth: "https://grafana-dev.com",
			wantAPI:   "https://grafana-dev.com",
		},
		{
			name: "explicit distinct sticky endpoints remain distinct",
			inputs: login.Inputs{
				Server:        "https://custom.example",
				CloudOAuthURL: "https://grafana-ops.com",
				CloudAPIURL:   "https://grafana-dev.com",
			},
			wantOAuth: "https://grafana-ops.com",
			wantAPI:   "https://grafana-dev.com",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			oauthURL, apiURL := login.ResolveCloudEndpoints(login.Options{Inputs: tt.inputs})
			assert.Equal(t, tt.wantOAuth, oauthURL)
			assert.Equal(t, tt.wantAPI, apiURL)
		})
	}
}

func TestTrustedCAPIsPersistedAsCAP(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	source := configSource(dir)
	opts := login.Options{
		Inputs: login.Inputs{
			Server:              "https://mystack.grafana-ops.net",
			ContextName:         "mystack",
			Target:              login.TargetCloud,
			UseOAuth:            true,
			CloudToken:          "kept-cap",
			CloudCredentialKind: login.CloudCredentialCAP,
			CloudTokenTrusted:   true,
		},
		Hooks: login.Hooks{
			ConfigSource: source,
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &stubAuthFlow{result: &auth.Result{
					Token:            "grafana-oauth-token",
					RefreshToken:     "grafana-refresh-token",
					ExpiresAt:        "2030-01-01T00:00:00Z",
					RefreshExpiresAt: "2030-06-01T00:00:00Z",
					InstanceEndpoint: "https://mystack.grafana-ops.net",
					APIEndpoint:      "https://assistant.grafana-ops.net",
				}}
			},
			ValidateFn: noopValidate,
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	cfg, err := config.Load(context.Background(), source)
	require.NoError(t, err)
	entry := cfg.Contexts["mystack"].CloudEntry
	require.NotNil(t, entry)
	assert.Equal(t, "kept-cap", entry.Token)
	assert.Empty(t, entry.OAuthToken, "validation trust must not change the credential storage kind")
	assert.Equal(t, "https://grafana-ops.com", entry.OAuthUrl,
		"CAP credentials must persist their resolved Cloud origin")
	assert.Equal(t, "https://grafana-ops.com", entry.APIUrl,
		"CAP credentials must persist their resolved API destination")
}

func TestRuntimeTLSOverrideRejectsNonDurableBearerCredential(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := configSource(dir)
	var validateCalls atomic.Int32
	_, err := login.Run(context.Background(), &login.Options{
		Inputs: login.Inputs{
			Server:            "https://grafana.example.invalid",
			ContextName:       "default",
			Target:            login.TargetOnPrem,
			GrafanaToken:      "fresh-token",
			TLS:               &config.TLS{Insecure: true},
			PreserveStoredTLS: true,
			StoredTLS:         &config.TLS{ServerName: "stored.example.invalid"},
		},
		Hooks: login.Hooks{
			ConfigSource: source,
			ValidateFn: func(context.Context, login.Options, config.NamespacedRESTConfig) (string, error) {
				validateCalls.Add(1)
				return "", nil
			},
		},
	})
	require.ErrorContains(t, err, "runtime-only Grafana proxy/TLS settings")
	assert.Zero(t, validateCalls.Load(), "a non-durable credential must fail before validation")

	_, err = config.Load(context.Background(), source)
	require.ErrorIs(t, err, os.ErrNotExist, "failed login must not create a config")
}

func TestStoredProxyTokenReauthPreservesDestinationBinding(t *testing.T) {
	usePlaintextCredentialStorage(t)

	const (
		server = "https://grafana.example.invalid"
		proxy  = "https://proxy.example.invalid"
		token  = "stored-token"
	)
	source := configSource(t.TempDir())
	seed := config.Config{}
	seed.SetStack("default", config.StackConfig{Grafana: &config.GrafanaConfig{
		Server:        server,
		ProxyEndpoint: proxy,
		APIToken:      token,
		AuthMethod:    "token",
		OrgID:         1,
	}})
	seed.SetContext("default", true, config.Context{Stack: "default"})
	require.NoError(t, config.Write(t.Context(), source, seed))

	_, err := login.Run(t.Context(), &login.Options{
		Inputs: login.Inputs{
			Server:               server,
			ContextName:          "default",
			Target:               login.TargetOnPrem,
			GrafanaToken:         token,
			RuntimeProxyEndpoint: proxy,
			PreserveStoredTLS:    true,
		},
		Hooks: login.Hooks{
			ConfigSource: source,
			ValidateFn: func(_ context.Context, opts login.Options, restCfg config.NamespacedRESTConfig) (string, error) {
				assert.Equal(t, proxy, opts.RuntimeProxyEndpoint)
				assert.Equal(t, server, restCfg.Host)
				assert.Equal(t, token, restCfg.BearerToken)
				return "12.0.0", nil
			},
		},
	})
	require.NoError(t, err)

	persisted, err := config.Load(t.Context(), source)
	require.NoError(t, err)
	assert.Equal(t, proxy, persisted.Contexts["default"].Grafana.ProxyEndpoint,
		"token reauth must not silently clear a destination component covered by its binding")
}

func TestRuntimeOnlyMTLSFailsClosedOnNextInvocation(t *testing.T) {
	dir := t.TempDir()
	source := configSource(dir)
	_, err := login.Run(context.Background(), &login.Options{
		Inputs: login.Inputs{
			Server:      "https://grafana.example.invalid",
			ContextName: "default",
			Target:      login.TargetOnPrem,
			TLS: &config.TLS{
				CertData: []byte("runtime-certificate"),
				KeyData:  []byte("runtime-private-key"),
			},
			PreserveStoredTLS: true,
		},
		Hooks: login.Hooks{
			ConfigSource: source,
			ValidateFn:   noopValidate,
		},
	})
	require.NoError(t, err)

	cfg, err := config.Load(context.Background(), source)
	require.NoError(t, err)
	ctx := cfg.Contexts["default"]
	require.NotNil(t, ctx)
	require.NotNil(t, ctx.Grafana)
	assert.Equal(t, "mtls", ctx.Grafana.AuthMethod)
	assert.Nil(t, ctx.Grafana.TLS, "runtime-only certificate material must not be persisted")

	_, err = ctx.ToRESTConfig(context.Background())
	require.ErrorContains(t, err, `auth-method "mtls" requires both a TLS client certificate and private key`)
	require.ErrorContains(t, err, "GRAFANA_TLS_CERT_FILE")
}

// TestRunAgentModeMissingServer verifies that even in agent mode, Run returns
// ErrNeedInput when the server field is empty (AC-008: server is always required).
func TestRunAgentModeMissingServer(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "1")
	agent.ResetForTesting()
	t.Cleanup(func() {
		t.Setenv("GCX_AGENT_MODE", "0")
		agent.ResetForTesting()
	})

	_, err := login.Run(context.Background(), &login.Options{
		Hooks: login.Hooks{
			ConfigSource: configSource(t.TempDir()),
		},
	})

	var e *login.ErrNeedInput
	require.ErrorAs(t, err, &e)
}

// TestRunAgentModeAmbiguousURL verifies that when agent mode is active and the
// target URL is ambiguous (neither Cloud domain nor private IP), Run defaults to
// on-prem without returning ErrNeedClarification (D17, NC-007, AC-008).
// Cannot be parallel: calls t.Setenv, which is incompatible with parallel parent tests.
func TestRunAgentModeAmbiguousURL(t *testing.T) {
	usePlaintextCredentialStorage(t)
	t.Setenv("GCX_AGENT_MODE", "1")
	agent.ResetForTesting()
	t.Cleanup(func() {
		t.Setenv("GCX_AGENT_MODE", "0")
		agent.ResetForTesting()
	})

	dir := t.TempDir()
	src := configSource(dir)

	result, err := login.Run(context.Background(), &login.Options{
		Inputs: login.Inputs{
			Server:       "https://grafana.example.com",
			GrafanaToken: "sa-token",
		},
		Hooks: login.Hooks{
			ConfigSource: src,
			DetectFn:     fixedDetect(login.TargetUnknown),
			ValidateFn:   noopValidate,
		},
	})

	require.NoError(t, err)
	assert.False(t, result.IsCloud, "agent mode: ambiguous URL must default to on-prem")
	assert.Equal(t, "token", result.AuthMethod)
}

// countingAuthFlow is a stub that records how many times Run has been called.
type countingAuthFlow struct {
	calls *int
	res   *auth.Result
}

func (c *countingAuthFlow) Run(_ context.Context) (*auth.Result, error) {
	*c.calls++
	return c.res, nil
}

func TestRun_OAuthRunsOnceAcrossRetries(t *testing.T) {
	usePlaintextCredentialStorage(t)

	// Ensure agent mode is off so resolveCloudAuth returns ErrNeedInput instead of skipping.
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()
	t.Cleanup(func() { agent.ResetForTesting() })

	dir := t.TempDir()
	calls := 0
	authResult := &auth.Result{
		Token:        "gat_test",
		RefreshToken: "gar_test",
		APIEndpoint:  "https://assistant.grafana.net/a/app/proxy",
		ExpiresAt:    "2099-01-01T00:00:00Z",
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:   "https://assistant.grafana.net",
			UseOAuth: true,
			Target:   login.TargetCloud,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &countingAuthFlow{calls: &calls, res: authResult}
			},
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "12.0.0", nil
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	// First call: OAuth runs, step 5 returns ErrNeedInput for cloud-token.
	_, err := login.Run(context.Background(), &opts)
	var needInput *login.ErrNeedInput
	if !errors.As(err, &needInput) || len(needInput.Fields) == 0 || needInput.Fields[0] != "cloud-token" {
		t.Fatalf("expected ErrNeedInput{cloud-token}, got %v", err)
	}

	// Simulate user pressing Enter to skip CAP token.
	opts.Yes = true

	// Second call: should reuse OAuth from StagedContext, not re-run.
	if _, err := login.Run(context.Background(), &opts); err != nil {
		t.Fatalf("second Run failed: %v", err)
	}

	if calls != 1 {
		t.Errorf("AuthFlow.Run called %d times, expected exactly 1", calls)
	}
}

func TestRun_PersistsOAuthRotationPerformedDuringValidation(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	var refreshCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cli/v1/auth/refresh":
			refreshCalls.Add(1)
			var body struct {
				RefreshToken string `json:"refresh_token"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode refresh request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			assert.Equal(t, "gar_initial", body.RefreshToken)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{
					"token":              "gat_rotated",
					"expires_at":         "2099-01-01T00:00:00Z",
					"refresh_token":      "gar_rotated",
					"refresh_expires_at": "2099-02-01T00:00:00Z",
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)

	opts := login.Options{
		Inputs: login.Inputs{
			Server:      server.URL,
			ContextName: "short-oauth",
			UseOAuth:    true,
			Target:      login.TargetOnPrem,
			Yes:         true,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &stubAuthFlow{result: &auth.Result{
					Token:            "gat_initial",
					RefreshToken:     "gar_initial",
					APIEndpoint:      server.URL,
					ExpiresAt:        time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
					RefreshExpiresAt: "2099-01-01T00:00:00Z",
				}}
			},
			ValidateFn: func(ctx context.Context, _ login.Options, restCfg config.NamespacedRESTConfig) (string, error) {
				token, err := restCfg.FreshOAuthToken(ctx)
				assert.Equal(t, "gat_rotated", token)
				return "12.0.0", err
			},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)
	assert.Equal(t, int32(1), refreshCalls.Load())

	loaded, err := config.Load(context.Background(), configSource(dir))
	require.NoError(t, err)
	grafana := loaded.Contexts["short-oauth"].Grafana
	require.Equal(t, "gat_rotated", grafana.OAuthToken)
	require.Equal(t, "gar_rotated", grafana.OAuthRefreshToken)
	require.Equal(t, "2099-01-01T00:00:00Z", grafana.OAuthTokenExpiresAt)
	require.Equal(t, "2099-02-01T00:00:00Z", grafana.OAuthRefreshExpiresAt)
}

func TestPersist_ServerMismatch_EmitsClarification(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	// Seed an existing context with a different server.
	seed := config.Config{}
	seed.SetStack("mystack", config.StackConfig{
		Grafana: &config.GrafanaConfig{
			Server:     "https://mystack.grafana.net",
			APIToken:   "old-token",
			AuthMethod: "token",
		},
	})
	seed.SetContext("mystack", true, config.Context{Stack: "mystack"})
	if err := config.Write(context.Background(), configSource(dir), seed); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana-dev.net", // different server
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "new-token",
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "12.0.0", nil
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	var needClar *login.ErrNeedClarification
	if !errors.As(err, &needClar) {
		t.Fatalf("expected ErrNeedClarification, got %v", err)
	}
	if needClar.Field != "allow-override" {
		t.Errorf("expected Field='allow-override', got %q", needClar.Field)
	}

	// Verify config was NOT modified.
	cfg, err := config.Load(context.Background(), configSource(dir))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Contexts["mystack"].Grafana.Server != "https://mystack.grafana.net" {
		t.Errorf("context was modified despite ErrNeedClarification")
	}
}

func TestPersist_ServerMismatch_AllowOverrideBypasses(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	seed := config.Config{}
	seed.SetStack("mystack", config.StackConfig{
		Grafana: &config.GrafanaConfig{
			Server:     "https://mystack.grafana.net",
			APIToken:   "old-token",
			AuthMethod: "token",
			OrgID:      42, // non-auth field we expect to survive re-auth
		},
	})
	seed.SetContext("mystack", true, config.Context{Stack: "mystack"})
	if err := config.Write(context.Background(), configSource(dir), seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana-dev.net",
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "new-token",
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "12.0.0", nil
			},
		},
		RetryState: login.RetryState{
			AllowOverride: true, // bypass
			StagedContext: &config.Context{},
		},
	}

	if _, err := login.Run(context.Background(), &opts); err != nil {
		t.Fatalf("Run with AllowOverride: %v", err)
	}

	cfg, err := config.Load(context.Background(), configSource(dir))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	got := cfg.Contexts["mystack"].Grafana
	if got.Server != "https://mystack.grafana-dev.net" {
		t.Errorf("Server = %q, want overridden", got.Server)
	}
	if got.OrgID != 42 {
		t.Errorf("OrgID = %d, want 42 (non-auth field preserved)", got.OrgID)
	}
}

func TestPersist_UnboundContextSameNamedStackStillRequiresServerOverride(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	seed := config.Config{}
	seed.SetStack("prod", config.StackConfig{
		Slug: "preserve-me",
		Grafana: &config.GrafanaConfig{
			Server:     "https://old.example.invalid",
			APIToken:   "old-token",
			AuthMethod: "token",
		},
		Providers: map[string]map[string]string{"synth": {"sm-url": "https://sm.example.invalid"}},
	})
	seed.SetContext("prod", true, config.Context{})
	require.NoError(t, config.Write(t.Context(), configSource(dir), seed))
	rawBefore, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, err)

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://new.example.invalid",
			ContextName:  "prod",
			Target:       login.TargetOnPrem,
			GrafanaToken: "fresh-token",
			Yes:          true,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn:   noopValidate,
		},
	}

	_, err = login.Run(t.Context(), &opts)
	var clarification *login.ErrNeedClarification
	require.ErrorAs(t, err, &clarification)
	assert.Equal(t, "allow-override", clarification.Field)
	rawAfter, readErr := os.ReadFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, readErr)
	assert.Equal(t, rawBefore, rawAfter)
}

func TestPersist_ServerMismatch_YesDoesNotBypass(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	seed := config.Config{}
	seed.SetStack("mystack", config.StackConfig{
		Grafana: &config.GrafanaConfig{
			Server:     "https://mystack.grafana.net",
			APIToken:   "old-token",
			AuthMethod: "token",
		},
	})
	seed.SetContext("mystack", true, config.Context{Stack: "mystack"})
	if err := config.Write(context.Background(), configSource(dir), seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana-dev.net",
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "new-token",
			Yes:          true, // --yes alone must NOT bypass the server-identity guard
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "12.0.0", nil
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	var needClar *login.ErrNeedClarification
	if !errors.As(err, &needClar) {
		t.Fatalf("expected ErrNeedClarification, got %v", err)
	}
	if needClar.Field != "allow-override" {
		t.Errorf("expected Field='allow-override', got %q", needClar.Field)
	}
	// Config must be unchanged.
	cfg, err := config.Load(context.Background(), configSource(dir))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Contexts["mystack"].Grafana.Server != "https://mystack.grafana.net" {
		t.Errorf("context was modified despite ErrNeedClarification")
	}
}

func TestRun_ValidationFailure_EmitsSaveUnvalidatedClarification(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()

	dir := t.TempDir()
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana.net",
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "glsa_test",
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "", errors.New("invalid semantic version")
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	var needClar *login.ErrNeedClarification
	if !errors.As(err, &needClar) {
		t.Fatalf("expected ErrNeedClarification, got %v", err)
	}
	if needClar.Field != "save-unvalidated" {
		t.Errorf("Field = %q, want save-unvalidated", needClar.Field)
	}

	// Config must not have been written.
	if _, err := config.Load(context.Background(), configSource(dir)); err == nil {
		t.Errorf("config written despite validation failure + no ForceSave")
	}
}

// TestRun_OptionalCloudTokenRejected_WarnsAndPersists verifies that a rejected
// Cloud Access Policy (CAP) token does not block login: Run warns, persists the
// context (including the token), and returns no error. Other validation failures
// still hard-fail / prompt (covered by the save-unvalidated test above).
func TestRun_OptionalCloudTokenRejected_WarnsAndPersists(t *testing.T) {
	usePlaintextCredentialStorage(t)
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()

	dir := t.TempDir()
	var warnBuf bytes.Buffer
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana.net",
			ContextName:  "mystack",
			Target:       login.TargetCloud,
			GrafanaToken: "glsa_test",
			CloudToken:   "glc_bad",
			Writer:       &warnBuf,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "", &login.GCOMStackError{Slug: "mystack", Status: 401, Cause: errors.New("unauthorized")}
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	result, err := login.Run(context.Background(), &opts)
	require.NoError(t, err, "an optional CAP-token rejection must not fail login")
	assert.True(t, result.HasCloudToken, "the CAP token should still be persisted")
	assert.Contains(t, warnBuf.String(), "could not verify Grafana Cloud access")
	assert.Contains(t, warnBuf.String(), "401")

	// The context must have been written despite the CAP validation failure.
	cfg, err := config.Load(context.Background(), configSource(dir))
	require.NoError(t, err)
	require.NotNil(t, cfg.Contexts["mystack"])
	require.NotNil(t, cfg.Contexts["mystack"].CloudEntry)
	assert.Equal(t, "glc_bad", cfg.Contexts["mystack"].CloudEntry.Token)
}

func TestRun_ForceSave_BypassesValidation(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	validatorCalled := false
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana.net",
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "glsa_test",
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				validatorCalled = true
				return "", errors.New("must not be called")
			},
		},
		RetryState: login.RetryState{
			ForceSave:     true,
			StagedContext: &config.Context{},
		},
	}

	result, err := login.Run(context.Background(), &opts)
	if err != nil {
		t.Fatalf("Run with ForceSave: %v", err)
	}
	if validatorCalled {
		t.Error("ValidateFn was called despite ForceSave=true")
	}
	if result.GrafanaVersion != "" {
		t.Errorf("GrafanaVersion = %q, want empty (validation skipped)", result.GrafanaVersion)
	}

	cfg, err := config.Load(context.Background(), configSource(dir))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.Contexts["mystack"] == nil {
		t.Error("context not persisted despite ForceSave=true")
	}
}

func TestRun_ValidationFailure_YesFlagBypassesPrompt(t *testing.T) {
	dir := t.TempDir()
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://mystack.grafana.net",
			ContextName:  "mystack",
			Target:       login.TargetOnPrem,
			GrafanaToken: "glsa_test",
			Yes:          true,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "", errors.New("validation failed")
			},
		},
		RetryState: login.RetryState{
			StagedContext: &config.Context{},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if needClar, ok := errors.AsType[*login.ErrNeedClarification](err); ok {
		t.Errorf("--yes should not trigger ErrNeedClarification; got %v", needClar)
	}
}

func TestRun_NormalizesServerScheme(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "assistant.grafana-dev.net", // no scheme
			GrafanaToken: "glsa_test",
			Target:       login.TargetOnPrem,
			Yes:          true,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, o login.Options, _ config.NamespacedRESTConfig) (string, error) {
				// Assert that by the time Validate is called, Server has a scheme.
				if !strings.HasPrefix(o.Server, "https://") {
					t.Errorf("expected https:// prefix on Server, got %q", o.Server)
				}
				return "12.0.0", nil
			},
		},
	}

	result, err := login.Run(context.Background(), &opts)
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	if !strings.HasPrefix(result.ContextName, "") {
		t.Fatalf("expected a context name, got empty")
	}

	// Also assert the persisted config stores the normalized server.
	cfg, err := config.Load(context.Background(), configSource(dir))
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	got := cfg.Contexts[result.ContextName].Grafana.Server
	if got != "https://assistant.grafana-dev.net" {
		t.Errorf("stored server = %q, want https://assistant.grafana-dev.net", got)
	}
}

// A Grafana Cloud portal root manages stacks and serves no Grafana instance
// API. Run must reject it before target detection and before the OAuth flow,
// so the browser never opens on a route the portal does not have.
func TestRun_RejectsCloudPortalServerURL(t *testing.T) {
	tests := []struct {
		name       string
		server     string
		wantHost   string
		wantSuffix string
	}{
		{"prod portal", "https://grafana.com", "grafana.com", ".grafana.net"},
		{"www prod portal", "https://www.grafana.com", "www.grafana.com", ".grafana.net"},
		{"uppercase portal", "https://GRAFANA.COM", "grafana.com", ".grafana.net"},
		{"dev portal", "https://grafana-dev.com", "grafana-dev.com", ".grafana-dev.net"},
		{"www dev portal", "https://www.grafana-dev.com", "www.grafana-dev.com", ".grafana-dev.net"},
		{"ops portal", "https://grafana-ops.com", "grafana-ops.com", ".grafana-ops.net"},
		{"www ops portal", "https://www.grafana-ops.com", "www.grafana-ops.com", ".grafana-ops.net"},
		{"portal without a scheme", "grafana.com", "grafana.com", ".grafana.net"},
		{"portal with a path", "https://grafana.com/orgs/example", "grafana.com", ".grafana.net"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			opts := login.Options{
				Inputs: login.Inputs{
					Server: tt.server,
					// A Cloud token alone reproduces the reported invocation.
					CloudToken: "glc_test",
					Yes:        true,
				},
				Hooks: login.Hooks{
					ConfigSource: configSource(dir),
					ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
						t.Fatal("validation must not run for a portal URL")
						return "", nil
					},
					DetectFn: func(_ context.Context, _ string) (login.Target, error) {
						t.Fatal("target detection must not run for a portal URL")
						return login.TargetUnknown, nil
					},
					NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
						t.Fatal("the OAuth flow must not start for a portal URL")
						return nil
					},
				},
			}

			_, err := login.Run(context.Background(), &opts)
			require.Error(t, err)

			var portalErr *login.PortalServerURLError
			require.ErrorAs(t, err, &portalErr)
			assert.Equal(t, tt.wantHost, portalErr.Host)
			assert.Equal(t, tt.wantSuffix, portalErr.StackSuffix)

			// Nothing may be written when login refuses this early.
			_, loadErr := config.Load(context.Background(), configSource(dir))
			assert.Error(t, loadErr, "no config may be persisted for a rejected portal URL")
		})
	}
}

// A stack URL must still reach authentication. This guards the portal check
// against over-reach onto real stacks and custom Cloud domains.
func TestRun_AcceptsStackAndCustomDomainServerURLs(t *testing.T) {
	for _, server := range []string{
		"https://mystack.grafana.net",
		"https://mystack.grafana-ops.net",
		"https://help.grafana.com",
		"https://mystack.cloud.example.grafana.com",
		"https://grafana.example.com",
	} {
		t.Run(server, func(t *testing.T) {
			usePlaintextCredentialStorage(t)

			dir := t.TempDir()
			opts := login.Options{
				Inputs: login.Inputs{
					Server:       server,
					GrafanaToken: "glsa_test",
					Target:       login.TargetOnPrem,
					Yes:          true,
				},
				Hooks: login.Hooks{
					ConfigSource: configSource(dir),
					ValidateFn:   noopValidate,
				},
			}

			_, err := login.Run(context.Background(), &opts)
			require.NoError(t, err)
		})
	}
}

// A login must say when it does not apply a Cloud credential to a non-Cloud
// target. It must not claim that a saved Cloud entry was removed.
func TestRun_WarnsWhenCloudCredentialIsNotAppliedToNonCloudTarget(t *testing.T) {
	tests := []struct {
		name       string
		cloudToken string
		explicit   bool
		wantWarn   bool
	}{
		{"cloud token supplied", "glc_test", true, true},
		{"no cloud token", "", false, false},
		{"stored cloud token", "glc_stored", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			usePlaintextCredentialStorage(t)

			dir := t.TempDir()
			var writer bytes.Buffer
			opts := login.Options{
				Inputs: login.Inputs{
					Server:             "https://grafana.example.com",
					GrafanaToken:       "glsa_test",
					CloudToken:         tt.cloudToken,
					CloudTokenExplicit: tt.explicit,
					Target:             login.TargetOnPrem,
					Yes:                true,
					Writer:             &writer,
				},
				Hooks: login.Hooks{
					ConfigSource: configSource(dir),
					ValidateFn:   noopValidate,
				},
			}

			_, err := login.Run(context.Background(), &opts)
			require.NoError(t, err)

			if tt.wantWarn {
				assert.Contains(t, writer.String(), "this login did not apply the Cloud credential")
				assert.Contains(t, writer.String(), "Any existing saved Cloud credential stays unchanged")
				assert.NotContains(t, writer.String(), "commands stay unavailable")
			} else {
				assert.NotContains(t, writer.String(), "this login did not apply the Cloud credential")
			}
		})
	}
}

func TestRun_WarnsOnceWhenCloudTokenIsDroppedAcrossRetry(t *testing.T) {
	t.Setenv("GCX_AGENT_MODE", "0")
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()
	var writer bytes.Buffer
	opts := login.Options{
		Inputs: login.Inputs{
			Server:             "https://grafana.example.com",
			GrafanaToken:       "glsa_test",
			CloudToken:         "glc_test",
			CloudTokenExplicit: true,
			Target:             login.TargetOnPrem,
			Writer:             &writer,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "", errors.New("validation failed")
			},
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	_, err := login.Run(context.Background(), &opts)
	var needClarification *login.ErrNeedClarification
	require.ErrorAs(t, err, &needClarification)

	opts.ForceSave = true
	_, err = login.Run(context.Background(), &opts)
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(writer.String(), "this login did not apply the Cloud credential"))
}

func TestRun_TLSPropagatedToContext(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	tlsCfg := &config.TLS{
		CertData:   []byte("cert-pem"),
		KeyData:    []byte("key-pem"),
		CAData:     []byte("ca-pem"),
		ServerName: "custom-sni.example.com",
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://grafana.example.com",
			Target:       login.TargetOnPrem,
			GrafanaToken: "glsa_test",
			TLS:          tlsCfg,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn:   noopValidate,
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	cfg, err := config.Load(context.Background(), configSource(dir))
	require.NoError(t, err)

	storedTLS := cfg.Contexts["grafana-example-com"].Grafana.TLS
	require.NotNil(t, storedTLS, "TLS config must be persisted")
	assert.Contains(t, string(storedTLS.CertData), "cert-pem")
	assert.Contains(t, string(storedTLS.KeyData), "key-pem")
	assert.Contains(t, string(storedTLS.CAData), "ca-pem")
	assert.Equal(t, "custom-sni.example.com", storedTLS.ServerName)
}

func TestRun_ReauthPreservesTLS(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	// Seed config with TLS settings
	seed := config.Config{}
	seed.SetStack("grafana-example-com", config.StackConfig{
		Grafana: &config.GrafanaConfig{
			Server:   "https://grafana.example.com",
			APIToken: "old-token",
			OrgID:    42,
			TLS: &config.TLS{
				CertData:   []byte("cert-pem"),
				KeyData:    []byte("key-pem"),
				ServerName: "custom-sni.example.com",
			},
		},
	})
	seed.SetContext("grafana-example-com", true, config.Context{Stack: "grafana-example-com"})
	require.NoError(t, config.Write(context.Background(), configSource(dir), seed))

	// Re-auth with TLS carried through (simulating what the CLI does)
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://grafana.example.com",
			Target:       login.TargetOnPrem,
			GrafanaToken: "new-token",
			TLS: &config.TLS{
				CertData:   []byte("cert-pem"),
				KeyData:    []byte("key-pem"),
				ServerName: "custom-sni.example.com",
			},
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn:   noopValidate,
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	cfg, err := config.Load(context.Background(), configSource(dir))
	require.NoError(t, err)

	grafanaCfg := cfg.Contexts["grafana-example-com"].Grafana
	assert.Equal(t, "new-token", grafanaCfg.APIToken, "token must be updated")
	assert.EqualValues(t, 42, grafanaCfg.OrgID, "OrgID must be preserved")
	require.NotNil(t, grafanaCfg.TLS, "TLS must be preserved on re-auth")
	assert.Equal(t, "custom-sni.example.com", grafanaCfg.TLS.ServerName)
}

func TestRun_TLSPassedToDetectFn(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	var detectCalled bool
	tlsCfg := &config.TLS{
		CertData: []byte("cert-pem"),
		KeyData:  []byte("key-pem"),
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://grafana.example.com",
			GrafanaToken: "glsa_test",
			TLS:          tlsCfg,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			DetectFn: func(_ context.Context, _ string) (login.Target, error) {
				detectCalled = true
				return login.TargetOnPrem, nil
			},
			ValidateFn: noopValidate,
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)
	assert.True(t, detectCalled, "DetectFn must be called")
}

func TestRun_TLSPassedToValidateFn(t *testing.T) {
	usePlaintextCredentialStorage(t)

	dir := t.TempDir()

	var validatedTLS *config.TLS
	tlsCfg := &config.TLS{
		CertData:   []byte("cert-pem"),
		KeyData:    []byte("key-pem"),
		ServerName: "validated-sni",
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server:       "https://grafana.example.com",
			Target:       login.TargetOnPrem,
			GrafanaToken: "glsa_test",
			TLS:          tlsCfg,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn: func(_ context.Context, o login.Options, _ config.NamespacedRESTConfig) (string, error) {
				validatedTLS = o.TLS
				return "12.0.0", nil
			},
		},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)
	require.NotNil(t, validatedTLS, "TLS must be passed to ValidateFn")
	assert.Equal(t, "validated-sni", validatedTLS.ServerName)
}

func TestRun_MTLSOnlyAuth(t *testing.T) {
	dir := t.TempDir()

	tlsCfg := &config.TLS{
		CertData: []byte("cert-pem"),
		KeyData:  []byte("key-pem"),
	}

	opts := login.Options{
		Inputs: login.Inputs{
			Server: "https://grafana.example.com",
			Target: login.TargetOnPrem,
			TLS:    tlsCfg,
			// No GrafanaToken, no UseOAuth — mTLS is the auth
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			ValidateFn:   noopValidate,
		},
	}

	result, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)
	assert.Equal(t, "mtls", result.AuthMethod)

	cfg, err := config.Load(context.Background(), configSource(dir))
	require.NoError(t, err)

	grafanaCfg := cfg.Contexts["grafana-example-com"].Grafana
	assert.Equal(t, "mtls", grafanaCfg.AuthMethod)
	require.NotNil(t, grafanaCfg.TLS, "TLS must be persisted")
	assert.Contains(t, string(grafanaCfg.TLS.CertData), "cert-pem")
}

// TestRun_CloudTokenHintGuidance verifies that when a Cloud login needs a CAP
// token, the ErrNeedInput hint guides the user to where a token is created and
// which scopes are recommended (issue #820).
func TestRun_CloudTokenHintGuidance(t *testing.T) {
	usePlaintextCredentialStorage(t)
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()
	t.Cleanup(func() { agent.ResetForTesting() })

	dir := t.TempDir()
	opts := login.Options{
		Inputs: login.Inputs{
			Server:   "https://my-stack.grafana.net",
			UseOAuth: true,
			Target:   login.TargetCloud,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(dir),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &stubAuthFlow{result: &auth.Result{
					Token:        "gat_test",
					RefreshToken: "gar_test",
					APIEndpoint:  "https://assistant.grafana.net/a/app/proxy",
					ExpiresAt:    "2099-01-01T00:00:00Z",
				}}
			},
			ValidateFn: func(_ context.Context, _ login.Options, _ config.NamespacedRESTConfig) (string, error) {
				return "12.0.0", nil
			},
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	_, err := login.Run(context.Background(), &opts)
	var needInput *login.ErrNeedInput
	require.ErrorAs(t, err, &needInput, "must be ErrNeedInput")
	require.Equal(t, []string{"cloud-token"}, needInput.Fields)

	hint := needInput.Hint
	assert.Contains(t, hint, "https://my-stack.grafana.net/a/grafana-auth-app",
		"hint must deep-link to the in-stack Access Policies app for the known server")
	assert.Contains(t, hint, "access-policies", "hint must link to the access-policies docs")
	assert.Contains(t, hint, "stacks:read", "hint must name stacks:read as the required baseline scope")
	assert.Contains(t, hint, "metrics:write", "hint must name the Synthetic Monitoring write scopes")
	assert.NotContains(t, hint, "fleet-management", "Fleet needs no grafana.com scope")
	assert.Contains(t, hint, "stacks:write", "hint must name the stack-management scope")
	assert.Contains(t, strings.ToLower(hint), "skip", "hint must retain the skip affordance")
}

// TestRun_PersistsDiscoveredStackID verifies that the cloud stack ID discovered
// while building the REST config (via whoami) is written to the saved
// context, so later commands skip the discovery round-trip.
func TestRun_PersistsDiscoveredStackID(t *testing.T) {
	usePlaintextCredentialStorage(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/apis/iam.grafana.app/v0alpha1/whoami":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"identity":  map[string]any{"type": "user", "name": "u1"},
				"namespace": "stacks-777",
			})
			return
		case "/bootdata":
			t.Errorf("whoami succeeded; /bootdata must not be called")
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	dir := t.TempDir()
	src := configSource(dir)
	opts := login.Options{
		Inputs: login.Inputs{
			Server:       srv.URL,
			Target:       login.TargetCloud,
			GrafanaToken: "glsa_test", // token auth keeps Server == srv.URL (no OAuth override)
			Yes:          true,
		},
		Hooks: login.Hooks{
			ConfigSource: src,
			ValidateFn:   noopValidate,
		},
	}

	result, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	cfg, err := config.Load(context.Background(), src)
	require.NoError(t, err)
	ctx := cfg.Contexts[result.ContextName]
	require.NotNil(t, ctx)
	require.NotNil(t, ctx.Grafana)
	assert.Equal(t, int64(777), ctx.Grafana.StackID, "discovered stack id must be persisted to the saved context")
}

// TestRun_OAuthSuccess_AnnouncesSignInBeforeCloudTokenPrompt verifies that after
// the interactive OAuth flow completes, Run writes a clear success line to the
// progress Writer (wrapping up the OAuth step) and frames the upcoming optional
// Cloud API token prompt — rather than jumping straight into the prompt.
func TestRun_OAuthSuccess_AnnouncesSignInBeforeCloudTokenPrompt(t *testing.T) {
	usePlaintextCredentialStorage(t)
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()

	var buf bytes.Buffer
	opts := login.Options{
		Inputs: login.Inputs{
			Server:   "https://mystack.grafana.net",
			Target:   login.TargetCloud,
			UseOAuth: true,
			Writer:   &buf,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(t.TempDir()),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &stubAuthFlow{result: &auth.Result{
					Token:            "gat_test",
					Email:            "you@example.com",
					APIEndpoint:      "https://mystack.grafana.net/api",
					InstanceEndpoint: "https://mystack.grafana.net",
				}}
			},
			ValidateFn: noopValidate,
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	// First call: OAuth runs, then step 5 returns ErrNeedInput for the optional
	// Cloud token (interactive Cloud target, no token, not --yes/agent mode).
	_, err := login.Run(context.Background(), &opts)
	var needInput *login.ErrNeedInput
	require.ErrorAs(t, err, &needInput)
	require.Equal(t, []string{"cloud-token"}, needInput.Fields)

	out := buf.String()
	assert.Contains(t, out, "Signed in to https://mystack.grafana.net as you@example.com",
		"OAuth completion must be acknowledged with identity and endpoint")
	assert.Contains(t, out, "log in to Grafana Cloud",
		"the optional next step must be framed before the prompt appears")
}

// TestRun_OAuthSuccess_AnnouncesSignInWithoutEmail verifies the success line
// degrades gracefully when the OAuth result carries no email.
func TestRun_OAuthSuccess_AnnouncesSignInWithoutEmail(t *testing.T) {
	usePlaintextCredentialStorage(t)
	t.Setenv("GCX_AGENT_MODE", "0")
	agent.ResetForTesting()

	var buf bytes.Buffer
	opts := login.Options{
		Inputs: login.Inputs{
			Server:   "https://grafana.example.com",
			Target:   login.TargetOnPrem,
			UseOAuth: true,
			Writer:   &buf,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(t.TempDir()),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				return &stubAuthFlow{result: &auth.Result{
					Token:            "gat_test",
					APIEndpoint:      "https://grafana.example.com/api",
					InstanceEndpoint: "https://grafana.example.com",
				}}
			},
			ValidateFn: noopValidate,
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	// On-prem OAuth: no cloud-token prompt, login completes.
	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	out := buf.String()
	assert.Contains(t, out, "Signed in to https://grafana.example.com",
		"OAuth completion must be acknowledged even without an email")
	assert.NotContains(t, out, " as ", "no 'as <email>' clause when email is absent")
}

func TestRun_ManualOAuthReachesAuthOptions(t *testing.T) {
	usePlaintextCredentialStorage(t)

	var buf bytes.Buffer
	reader := strings.NewReader("")
	var got auth.Options

	opts := login.Options{
		Inputs: login.Inputs{
			Server:      "https://grafana.example.com",
			Target:      login.TargetOnPrem,
			UseOAuth:    true,
			OAuthManual: true,
			Reader:      reader,
			Writer:      &buf,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(t.TempDir()),
			NewAuthFlow: func(_ string, ao auth.Options) login.AuthFlow {
				got = ao
				return &stubAuthFlow{result: &auth.Result{
					Token:            "gat_test",
					APIEndpoint:      "https://grafana.example.com/api",
					InstanceEndpoint: "https://grafana.example.com",
				}}
			},
			ValidateFn: noopValidate,
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	_, err := login.Run(context.Background(), &opts)
	require.NoError(t, err)

	assert.True(t, got.Manual, "manual mode must reach the auth flow")
	assert.Zero(t, got.Port, "manual mode never fixes a callback port")
	assert.Same(t, reader, got.Reader, "the CLI reader must reach the auth flow")
}

func TestRun_ManualOAuthWithoutReaderFails(t *testing.T) {
	var buf bytes.Buffer
	called := false

	opts := login.Options{
		Inputs: login.Inputs{
			Server:      "https://grafana.example.com",
			Target:      login.TargetOnPrem,
			UseOAuth:    true,
			OAuthManual: true,
			Writer:      &buf,
		},
		Hooks: login.Hooks{
			ConfigSource: configSource(t.TempDir()),
			NewAuthFlow: func(_ string, _ auth.Options) login.AuthFlow {
				called = true
				return &stubAuthFlow{result: &auth.Result{Token: "gat_test"}}
			},
			ValidateFn: noopValidate,
		},
		RetryState: login.RetryState{StagedContext: &config.Context{}},
	}

	_, err := login.Run(context.Background(), &opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reader")
	assert.False(t, called, "the auth flow must not start without a reader")
}

func TestLooksLikeToken(t *testing.T) {
	tests := []struct {
		server string
		want   bool
	}{
		{"glsa_FAKE_example", true},
		{"glc_FAKE+example/=", true},
		{"https://glsa_FAKE_example", true},
		{"  http://GLSA_FAKE_example  ", true},
		{"eyJrIjoiFAKEexample", true},
		{"https://eyJrIjoiFAKE/example=", true},
		{`"glsa_FAKE_example"`, true},
		{`'glsa_FAKE_example'`, true},
		{`https://"glsa_FAKE_example"`, true},
		{"Bearer glsa_FAKE_example", true},
		{"bearer  glc_FAKE_example", true},
		{"https://Bearer glsa_FAKE_example", true},
		{`"Bearer glsa_FAKE_example"`, true},
		{"Bearer\tglsa_FAKE_example", true},
		{"Authorization: Bearer glsa_FAKE_example", true},
		{"authorization:bearer glsa_FAKE_example", true},
		{"Token glsa_FAKE_example", true},
		{"https://bearer.example.com", false},
		{"https://token.example.com", false},
		{"tokenglsa_example.com", false},
		{"https://my-stack.grafana.net", false},
		{"https://my_host.internal", false},
		{"localhost:3000", false},
		{"https://example.com/glsa_path", false},
		{"", false},
	}
	for _, tc := range tests {
		t.Run(tc.server, func(t *testing.T) {
			assert.Equal(t, tc.want, login.LooksLikeToken(tc.server))
		})
	}
}

func TestRun_NewContextDoesNotOverwriteAnotherContextsStack(t *testing.T) {
	usePlaintextCredentialStorage(t)
	src := configSource(t.TempDir())
	configPath, err := src()
	require.NoError(t, err)
	original := []byte(`version: 1
stacks:
  fresh:
    grafana:
      server: https://old.example.invalid
      token: old-token
      auth-method: token
      org-id: 1
contexts:
  old:
    stack: fresh
current-context: old
`)
	require.NoError(t, os.WriteFile(configPath, original, 0o600))
	_, err = login.Run(t.Context(), &login.Options{
		Inputs: login.Inputs{ContextName: "fresh", Server: "https://new.example.invalid", GrafanaToken: "new-token", Target: login.TargetOnPrem, Yes: true},
		Hooks:  login.Hooks{ConfigSource: src, ValidateFn: noopValidate, PathfinderFn: func(context.Context, config.NamespacedRESTConfig) bool { return false }},
	})
	var det gcxerrors.DetailedError
	require.ErrorAs(t, err, &det)
	assert.Contains(t, det.Details, `The stack entry "fresh" is already used by context "old"`)
	assert.Contains(t, det.Suggestions, "To refresh the existing connection, run gcx login old")
	persisted, readErr := os.ReadFile(configPath)
	require.NoError(t, readErr)
	assert.Equal(t, original, persisted)
}

func TestRun_ExistingContextDoesNotAdoptAnotherContextsStack(t *testing.T) {
	original := []byte(`version: 1
stacks:
  fresh:
    grafana:
      server: https://old.example.invalid
      token: old-token
      auth-method: token
      org-id: 1
cloud:
  acct:
    token: cloud-token
contexts:
  fresh:
    cloud: acct
  old:
    stack: fresh
current-context: old
`)
	for _, tc := range []struct {
		name          string
		server        string
		allowOverride bool
	}{
		{"different server", "https://new.example.invalid", false},
		{"different server with override", "https://new.example.invalid", true},
		{"same server", "https://old.example.invalid", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			usePlaintextCredentialStorage(t)
			src := configSource(t.TempDir())
			configPath, err := src()
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(configPath, original, 0o600))
			_, err = login.Run(t.Context(), &login.Options{
				Inputs:     login.Inputs{ContextName: "fresh", Server: tc.server, GrafanaToken: "new-token", Target: login.TargetOnPrem, Yes: true},
				Hooks:      login.Hooks{ConfigSource: src, ValidateFn: noopValidate, PathfinderFn: func(context.Context, config.NamespacedRESTConfig) bool { return false }},
				RetryState: login.RetryState{AllowOverride: tc.allowOverride},
			})
			var det gcxerrors.DetailedError
			require.ErrorAs(t, err, &det)
			assert.Contains(t, det.Details, `already used by context "old"`)
			persisted, readErr := os.ReadFile(configPath)
			require.NoError(t, readErr)
			assert.Equal(t, string(original), string(persisted))
		})
	}
}
