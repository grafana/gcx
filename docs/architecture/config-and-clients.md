# Configuration, clients, and transport

This guide covers the consumer contract from stored configuration files to an authenticated HTTP or Kubernetes client on host and WebAssembly. The [configuration reference](../sources/configuration.md) owns field names and setup examples; package comments in [`internal/config/`](../../internal/config/), [`internal/auth/`](../../internal/auth/), and [`internal/login/`](../../internal/login/) own storage and OAuth internals.

## Stored model and source layers

Version-1 configuration separates connection ownership from context selection: a `stacks.<name>` entry owns a Grafana destination and credential together; a `cloud.<name>` entry owns a Cloud API destination and credential together; `contexts.<name>` references them and adds datasource defaults. YAML fields use kebab-case; env vars use `UPPER_SNAKE_CASE` (provider env overrides normalize underscores to hyphens).

[`LoadLayered`](../../internal/config/loader.go) selects either one explicit file (`--config`, else `GCX_CONFIG`) or merges discovered layers lowest-to-highest:

1. **System** — platform config directory (`XDG_CONFIG_DIRS`)
2. **User** — `$HOME/.config/gcx/config.yaml`, else platform XDG location (first existing wins; initialized with `default` if none exist)
3. **Repository** — `.gcx.yaml` in the current working directory

[`MergeConfigs`](../../internal/config/merge.go) enforces atomic credential boundaries:

| Section | Higher-priority behavior | Why |
| --- | --- | --- |
| Named `stacks` and `cloud` entries | Replace the whole entry | Prevents a higher layer from swapping a destination while inheriting another source's credential |
| Named `contexts`, global `resources` / `diagnostics` | Merge fields | References select complete entries; defaults and settings can vary independently |

`credentials.keychain` (`on` default, or `off`) is trusted policy resolved once per invocation (`GCX_KEYCHAIN` → explicit file, or user → system in discovery mode). An auto-discovered `.gcx.yaml` cannot change it.

## Context selection, overrides, and repo trust

Commands select a context before applying env overrides:

```text
--context → GCX_CONTEXT → current-context → default
```

Unknown explicit names fail. [`ParseEnvIntoContext`](../../internal/config/envparse.go) detaches the selected runtime view before applying process-local `GRAFANA_*` overrides so sibling contexts and stored stacks stay untouched:

- Blank or whitespace-only credential env vars do not replace stored credentials (including secret provider keys).
- A nonblank `GRAFANA_TOKEN` selects token auth for that invocation; `GRAFANA_PASSWORD` alone does not select Basic auth.
- **Repository trust boundary:** fresh credentials (flags, prompts, env, OAuth, or file-backed client certs) cannot combine with a destination (server, proxy, or TLS identity) from an auto-discovered `.gcx.yaml`. Rejected credentials remain evidence of configured auth and fail pre-network — never fall back to anonymous requests. Explicit `--config` or `GCX_CONFIG` authorizes the file.
- **Direct-provider loaders** resolve endpoint, auth, and stack metadata from one snapshot and require an endpoint env override to pair with a fresh credential env override.
- **Generic resource operations** propagate their immutable explicit config selection through `context.Context` into lazy adapters.

### Literal edits and destination changes

Mutations load a single raw layer via [`LoadForWrite`](../../internal/config/loader.go) rather than flattening merged views. [`SetValue` and `UnsetValue`](../../internal/config/editor.go) traverse literal dot-separated YAML paths (`stacks.primary.grafana.server`, `contexts.operations.stack`) without following references.

- Changing a destination (Grafana server/OAuth proxy, direct-provider endpoint, or Cloud API/OAuth origin) clears its bound credentials unless the edit is normalization-equivalent.
- Adding a config field starts in [`types.go`](../../internal/config/types.go) with matching YAML/JSON tags, optional env tag, and `datapolicy:"secret"` when sensitive. Provider keys use registered `ConfigKey` declarations (`config view` redacts secrets and unknown provider keys by default).
- Secrets are bound to source + owner + field + normalized destination/TLS bytes in [`keychain.go`](../../internal/config/keychain.go); [`migrate.go`](../../internal/config/migrate.go) handles legacy pre-versioned files.

## From resolved context to client

Pick the client whose protocol matches the destination:

```text
resolved Context
  ├─ ToRESTConfig → NamespacedRESTConfig
  │    ├─ dynamic.NewDefaultVersionedClient → Grafana /apis resources
  │    └─ rest.HTTPClientFor                → Grafana query/search/proxy APIs
  ├─ EffectiveGrafanaAuthMethod + EffectiveGrafanaTLS → small direct /api probes
  └─ providers.ConfigLoader → typed product REST client (httputils.NewDefaultClient)
```

[`Context.ToRESTConfig`](../../internal/config/types.go) builds a `NamespacedRESTConfig` (client-go `rest.Config` + `Namespace` + `GrafanaURL`, where `GrafanaURL` keeps the user-facing stack URL even when OAuth routes through the assistant proxy). `LoadGrafanaConfigWithContext` wires OAuth token persistence automatically; callers building OAuth REST configs manually must wire persistence before issuing requests.

### Namespace resolution and discovery

[`resolveNamespace`](../../internal/config/stack_id.go) resolves in order: configured `StackID` (`stacks-N`) → memoized discovery (`stacks-N`) → configured `OrgID` (`org-N`) → unresolved error in strict validation.

Discovery probes `/apis/iam.grafana.app/v0alpha1/whoami` (via the assistant proxy for OAuth, without refreshing) and falls back to anonymous `/bootdata` on non-stack/failed responses (skipping `/bootdata` if direct whoami was unreachable on the same host). Results are memoized per server for the process; transient/network/429/5xx errors are not cached.

### API paths

Declare each client API path as a named constant in the client file. For variable segments, use a format constant and escape every caller-supplied identifier with `url.PathEscape` before interpolation; encode query parameters separately.

### Other Grafana protocols

- Direct checks in [`internal/grafana`](../../internal/grafana/client.go) (`/api/health`, `/api/user`, anonymous `/api/frontend/settings`) use plain HTTP with the shared auth/TLS selectors (OAuth health checks run anonymously at the direct Grafana URL) and omit response bodies on non-2xx errors.
- Datasource queries and global search (`search.grafana.app`) use `rest.HTTPClientFor`. Unified-query clients share `internal/query/grafanaquery` and `internal/query/dataframe`.
- Dynamic operations translate Kubernetes status errors via [`ParseStatusError`](../../internal/resources/dynamic/errors.go) so `apierrors.IsNotFound` predicates keep working; keep CLI exit-code mapping in `cmd/gcx/fail/`.

## Destination and credential selection

Credentials belong to a specific destination — never reuse a Grafana credential for an unrelated direct product API:

| Destination | Credential and route | Lifecycle |
| --- | --- | --- |
| Grafana resource/query APIs | Selected OAuth, service-account token, Basic, mTLS, or exec helper | OAuth refreshes; exec re-runs its helper on expiry; others rotate externally |
| Assistant proxy (Grafana OAuth) | Grafana OAuth bearer via `/api/cli/v1/proxy` | Refresh and persistence are coupled |
| Cloud API and supported product clients | Named Cloud CAP or direct Cloud OAuth | CAP rotates manually; Cloud OAuth re-logs in on expiry |
| Direct product API | Provider-selected credential for its bound endpoint | Use `LoadDirectProviderSnapshot` |

[`Context.EffectiveGrafanaAuthMethod`](../../internal/config/grafana_auth.go) and `EffectiveGrafanaTLS` are the single authoritative selectors. Reuse `ToRESTConfig` where possible; bespoke clients must call both selectors instead of inspecting config fields directly.

- Explicit `auth-method` selects one of `oauth`, `token`, `basic`, `mtls`, or `exec` (with nonblank runtime `GRAFANA_TOKEN` overriding to token mode for that invocation). Legacy entries infer OAuth → token → Basic → mTLS/anonymous, honoring credential rejection evidence.
- `exec` is explicit-only, never inferred, and uses `ServerTrustOnly()` TLS: custom CA and server-trust settings apply, client certificates don't. Build its client only through `NewNamespacedRESTConfig` or [`(*Context).NewExecHTTPClient`](../../internal/config/rest.go) (for bespoke requests). Both build an `*http.Client` with `rest.HTTPClientFor`, which runs the `client-go` exec plugin (`client.authentication.k8s.io/v1`); the wrapped transport passes through `httputils.WireTransport`, logging and `retry.Transport`, and `sameOriginExecTransport` strips `Authorization` (using `auth.SameOrigin`) on cross-origin redirects.
- `exec` credentials are bound to the destination loaded from disk (`loadedExecDestination`: server, proxy, and TLS/CA). A later change to any of them must not reuse the loaded helper command, so the command can't be redirected at another destination. Auto-discovered repository-local `.gcx.yaml` files are rejected for `exec` unless authorized with `--config`.
- In agent mode `StdinUnavailable` is set so a helper can't block on a terminal; users set `interactive-mode: Never`. `client-go` runs the helper with a non-context `exec.Command`, so context cancellation doesn't kill an in-flight helper; don't rely on it for timeouts.
- OAuth wraps transport with [`RefreshTransport`](../../internal/auth/transport.go) (leaving `rest.Config.BearerToken` empty) and respects an already-set `Authorization` header. Requests that get the bearer injected, already carry this transport's own bearer, or carry any bearer on a redirect from the proxy, must match `ProxyEndpoint`'s scheme, host and port (default ports normalised), so a redirect to another origin never receives it. Namespace discovery's whoami request refuses cross-origin redirects for the same reason, apart from a same-host http to https upgrade on default ports. Login orchestration (`internal/login/`), PKCE/callback handling (`internal/auth/`), and guarded persistence (`internal/config/login_mutation.go`) keep prompts in the CLI and never echo redirect URLs or codes in errors. See the [login reference](../sources/login.md) for user troubleshooting.

## Request transport on host and WebAssembly

Every HTTP client must pass through [`httputils.WireTransport`](../../internal/httputils/wire.go) — via `httputils.NewClient`/`NewDefaultClient`, `ToRESTConfig` + `rest.HTTPClientFor`, or a shared client built from them. A bare `http.Client` bypasses retries, logging, caller metadata, and the WebAssembly host transport.

- **Logging:** ordinary `-vvv` logs method, URL, status, and duration. Opt-in `--insecure-log-http-payload -vvv` dumps full headers and bodies (including credentials) near the wire and buffers non-event-stream bodies. `NewClient(ctx, …)` and `NewDefaultClient(ctx)` read the flag from `ctx`; set `ClientOpts.OmitPayloadDump` on clients whose requests carry secrets in the body (OAuth code exchanges, source map uploads).
- **Rate limiting:** client-go resource clients apply a rate limiter; plain `rest.HTTPClientFor` does not. Resource batches separately bound concurrency via `errgroup.SetLimit` (see [concurrency limits](resource-model.md#concurrency-limits)).

### WebAssembly host boundary

In `GOOS=wasip1` builds, [`wire_wasip1.go`](../../internal/httputils/wire_wasip1.go) replaces outbound sockets with `gcx_http` host imports. Auth selection and outer middleware stay in the guest; DNS, TLS, proxy handling, and network policy belong to the host (guest `TLSConfig` does not control host TLS).

- Always close response bodies even after EOF so host exchange handles are released.
- Never let a host import call back into the guest while active.
- Keep native and `*_wasip1.go` variants in sync, and reload any package-`init` env/host reads in [`preinit_wasip1.go`](../../cmd/gcx/preinit_wasip1.go) for the pre-initialized reactor. Verify changes with `mise run vet:wasip1` and the [sandbox build](../../experimental/sandbox/README.md).
