# Client and API communication

This guide starts with a resolved `config.Context`. The [configuration guide](config-system.md) owns file layering, reference resolution, source trust, and durable storage. Here the implementer chooses a client, selects credentials for its destination, and follows login or refresh through to the request transport.

## From resolved context to client

Use the client whose protocol matches the destination:

```text
resolved Context
  |
  +-> ToRESTConfig -> NamespacedRESTConfig
  |                    +-> dynamic client -> Grafana resource /apis
  |                    +-> rest.HTTPClientFor -> Grafana query/search APIs
  |
  +-> selected Grafana auth/TLS -> small direct /api probes
  |
  +-> provider config loader -> typed product REST client
```

[`Context.ToRESTConfig`](../../internal/config/types.go) delegates to [`NewNamespacedRESTConfig`](../../internal/config/rest.go), which validates the selected Grafana authentication, maps TLS, resolves the namespace, sets `APIPath: "/apis"`, and supplies the user agent. `NamespacedRESTConfig` embeds client-go's `rest.Config` plus `Namespace` and `GrafanaURL`. `GrafanaURL` always retains the user-facing stack URL even when OAuth changes the request `Host`. The CLI's `LoadGrafanaConfigWithContext` wires token persistence after building this configuration. Callers constructing OAuth configs themselves must wire the persistence lifecycle before issuing requests that can refresh.

```go
// A resolved namespaced REST configuration carries auth, TLS, and transport.
client, err := dynamic.NewDefaultVersionedClient(restCfg)
// For a JSON protocol that does not need Kubernetes resource machinery:
httpClient, err := rest.HTTPClientFor(&restCfg.Config)
```

[`NamespacedClient`](../../internal/resources/dynamic/namespaced_client.go) scopes operations to the configured namespace and descriptor's GVR. List with an explicit limit returns one page and its continuation token; without a limit, client-go's pager fetches all pages. `VersionedClient` re-fetches the stored API version only when `status.conversion.failed` is true and `storedVersion` is available. A successful conversion keeps the requested representation. See [resource routing and operations](resource-model.md) for how these clients participate in the shared pipeline.

### Namespace resolution and discovery

[`resolveNamespace`](../../internal/config/stack_id.go) uses this order:

```text
configured StackID -> stacks-N (no discovery)
otherwise          -> memoized stack discovery -> stacks-N
discovery fails    -> configured OrgID -> org-N
no usable ID       -> unresolved Cloud namespace (strict validation rejects it)
```

Discovery first requests `/apis/iam.grafana.app/v0alpha1/whoami` and parses its `namespace`. A non-stack namespace, failed response, or missing namespace falls back to anonymous `/bootdata` and its `settings.namespace`. OAuth whoami uses the assistant proxy; other methods use the Grafana server. Probes use selected TLS and a dedicated client with a bounded timeout and no retry. The whoami probe sends the current credential without refreshing it because persistence hooks are not yet available. If the proxy rejects that credential, discovery tries anonymous `/bootdata`.

An unreachable direct whoami skips `/bootdata` because both use the same host. An unreachable OAuth proxy still permits the direct fallback. Results are memoized per server for the process: success and an answered, nontransient absence of a stack ID are cached; network, TLS, 429, and 5xx failures are not. Validation with an OrgID skips discovery; a configured StackID also avoids a new call but is checked against any successful cached result. Runtime namespace resolution can still discover a Cloud namespace before falling back to OrgID.

### API paths

Declare each client API path as a named constant in the client file. For variable segments, use a format constant and escape each caller-supplied identifier with `url.PathEscape` before interpolation. Encode query parameters separately so a value cannot change the path or introduce another parameter.

### Other Grafana protocols

Direct checks in [`internal/grafana`](../../internal/grafana/client.go) use plain HTTP for `/api/health`, `/api/user`, and anonymous `/api/frontend/settings`. They share authoritative auth/TLS selection but do not use the dynamic client. OAuth health checks are anonymous at the direct Grafana destination, where the assistant OAuth bearer is not valid. Non-2xx responses carry status without the response body, which might echo secrets.

Datasource query clients and global resource search use `rest.HTTPClientFor`, retaining auth and transport without GVK resolution or `Unstructured` objects. Query clients own JSON payloads and decoding. The shared `internal/query/grafanaquery` transport owns unified-query POST, legacy `/api/ds/query` fallback, and response limits; `internal/query/dataframe` owns the frame envelope. Global search uses the namespaced `search.grafana.app` API and returns ranked matches rather than manifests. [Extension mechanics](extensions.md) explains query command composition.

### Error translation

Dynamic operations translate Kubernetes status errors with [`ParseStatusError`](../../internal/resources/dynamic/errors.go). `APIError` formats status, reason, and message while retaining the `APIStatus` interface, so predicates such as `apierrors.IsNotFound` still work. Other errors pass through unchanged, preserving transport and cancellation chains. Keep protocol translation in the client; CLI exit-code and output policy belongs to the command/error layers.

## Destination and credential selection

A credential belongs to an API destination, not to every HTTP client a command happens to construct:

| Destination | Credential and route | Lifecycle |
| --- | --- | --- |
| Grafana resource/query APIs | Selected Grafana OAuth, service-account token, Basic, or mTLS identity | OAuth refreshes; other identities rotate externally |
| Assistant proxy for Grafana OAuth | Grafana OAuth bearer through `/api/cli/v1/proxy` | Refresh and persistence are coupled |
| Cloud API and supported product clients | Named Cloud CAP or direct Cloud OAuth credential | CAP rotates manually; Cloud OAuth requires login again on expiry |
| Product-specific direct API | Provider-selected credential for its bound endpoint | Provider-owned; use its config loader |

Grafana and direct Cloud OAuth are independent PKCE exchanges. A Cloud entry retains the exact OAuth/API origin pair, expiry, and granted scopes. Direct Cloud OAuth has no refresh token and does not yet have CAP parity across every product client. Provider clients must use their supported credential contract. They must not assume a Grafana credential also authorizes a direct product API.

### One Grafana auth selector

[`Context.EffectiveGrafanaAuthMethod`](../../internal/config/grafana_auth.go) and `EffectiveGrafanaTLS` are the authoritative selectors. Reuse `ToRESTConfig` where possible. Bespoke clients must use both selectors instead of testing populated fields in their own order.

An explicit `auth-method` selects exactly one of `oauth`, `token`, `basic`, or `mtls`. A nonblank runtime `GRAFANA_TOKEN` is an invocation-only exception that selects token mode without changing persisted configuration. `GRAFANA_PASSWORD` can replace an already selected Basic password but cannot select Basic on its own. Legacy entries with no method infer OAuth, token, Basic, then mTLS/anonymous. Rejection evidence participates in that selection, so a withheld credential cannot silently fall through to another method.

OAuth requires its proxy plus an access or refresh token; refresh-only is valid. Token and explicit Basic modes require complete credentials; legacy Basic retains support for an empty password. mTLS needs both client certificate and key and sends no Authorization header. Explicit non-mTLS methods discard stale client certificate/key material while retaining server trust settings such as CA, SNI, and verification policy. TLS file bytes are captured for binding and transport use; externally renewed certificates take effect on the next invocation.

Token mode sets `rest.Config.BearerToken`; Basic sets `Username` and `Password`. OAuth instead leaves `BearerToken` empty and wraps transport with `RefreshTransport`, avoiding a second client-go auth layer. Its `Host` becomes `<proxy-endpoint>/api/cli/v1/proxy`; deep links use `GrafanaURL`. The refresh transport respects an already supplied Authorization header, allowing a protocol-specific request to carry its own selected auth.

## Login, refresh, and credential persistence

[`internal/login`](../../internal/login/) owns orchestration and validation; [`internal/auth`](../../internal/auth/) owns PKCE, callback/exchange, and refresh; [`internal/config`](../../internal/config/) owns source selection and durable credential mutation. The CLI owns prompts and presentation. The user-facing [login reference](../reference/login.md) owns setup and troubleshooting.

### Login orchestration

`login.Run(ctx, *Options)` receives inputs, injected hooks, and retry state. It is UI-free: it does not prompt or read process stdin. Missing input returns `ErrNeedInput`; ambiguous choices return `ErrNeedClarification`. The CLI fills options and re-enters. `StagedContext` retains successful authentication, and the resolved target survives retries, so a later question cannot repeat an already completed browser exchange.

```text
CLI input -> Run -> normalize server -> detect target -> resolve Grafana auth
                 -> derive context name -> optional Cloud auth
                 -> validate -> guarded persistence -> result
             |
             +-> typed input/clarification sentinel -> CLI answer -> retry
```

Target detection uses known Cloud suffixes first, then loopback/private-network heuristics, then a bounded anonymous frontend-settings probe. Explicit Cloud selection bypasses detection. Unknown targets ask an interactive caller; `--yes` or agent mode treats them as on-premises.

Validation checks health, `/apis` discovery, the Grafana 12+ floor when a version is parseable, and optionally GCOM stack reachability for a newly supplied, untrusted CAP. Hidden or unparseable versions do not block login. Basic login also checks the signed-in user. Validation does not persist partial state. Interactive callers can explicitly choose to save an unvalidated connection; `--yes` and agent mode do not grant that exception.

### Login owner and destination guards

Before authentication, the CLI chooses the raw mutation owner. Explicit config selection is authoritative. Discovered layers permit inference only when the entries/bindings that the operation can mutate have one unambiguous, non-shadowed owner. Cloud-only login can inherit a stack binding because it will not mutate that stack. Credentials reload from the raw owner rather than from the merged runtime view. Inference alone cannot authorize a discovered repository file for fresh credentials.

[`LoginMutationGuard`](../../internal/config/login_mutation.go) pins the owner's revision and relevant bindings before the browser opens. Discovery-mode login also pins the complete source set and revisions; explicit mode pins the selected file only. Guarded reload suppresses migration writes. Changed bytes, a changed binding, or a discovered source appearing/disappearing aborts persistence.

Stored credentials are checked against the complete effective destination before target detection or validation can present them. Changing servers requires explicit interactive confirmation or server-override intent; `--yes` alone cannot authorize it. Fresh bearer credentials require persisted and runtime proxy/TLS destinations to agree. OAuth checks again after exchange supplies its proxy; a conflicting issuer/proxy override must be removed. Pure mTLS may use runtime-only transport settings with a warning because login saves no bearer.

New login creates a stack named after the context and a binding, then makes the context current. Re-authentication updates auth-bearing fields while preserving resource/provider settings and datasource defaults; destination/identity changes clear affected bound credentials. A changed shared Cloud credential, endpoint, or metadata gets a unique copy and rebinds only the initiating context. Sharing and name reservations come from the entire layered snapshot, preventing a raw-owner reload from undercounting references. A same-named stack in another layer cannot be silently shadowed; Cloud collisions can allocate a new name.

### Browser exchange and callback ownership

Before starting OAuth, gcx probes credential-store write/read/delete capability. It generates state and a PKCE verifier/challenge; only the challenge goes to the consent page. The normal flow starts a loopback callback listener, while manual mode reads a pasted redirect URL. Both paths reach the same semantic callback handler:

```text
state + challenge -> browser consent
  -> callback(code, state, endpoint)
  -> validate state and trusted exchange endpoint
  -> exchange(code, verifier) -> access/refresh tokens + proxy destination
  -> validate connection -> guarded save
```

The instance exchange endpoint is restricted to trusted Grafana stack suffixes and loopback. A request with another attempt's state cannot consume this attempt's callback. Missing code or an invalid endpoint leaves the attempt live; only a request that reaches exchange, or reports the provider's cancellation or error, consumes it. Browser cancellation remains a typed outcome.

Without a server, the Cloud launcher selects a stack and returns its destination. Signup uses the same orchestrator with account creation and stack sign-in before consent. It requires a new connection, rejects existing bindings/name collisions and destination overrides before the browser opens, skips optional Cloud auth, and treats validation failure as an error rather than offering an unvalidated save. Browser authorization success is separate from a saved connection.

### Remote and manual callbacks

Manual mode opens no listener. The browser's failed loopback navigation leaves the complete redirect URL available for pasting. It contains no verifier, and errors must not echo it. For direct Cloud OAuth, authorize and exchange reuse one byte-identical `redirect_uri`.

In an interactive SSH session, a paste watcher races with the callback server, so port forwarding and pasting remain available together. The exchange claim occurs after state/code checks and is shared between routes: only one can spend the authorization code. Bad pastes retry; EOF ends the paste route but leaves the callback listening. The losing route is silent or renders callback success.

The watcher uses a separately opened, cancellable `/dev/tty`, never stdin. Closing waits for its reader and flushes incomplete terminal input on supported platforms so callback text cannot later become shell input. Do not call `File.Fd` on this handle: it restores blocking mode and prevents cancellation. [`TestOpenPasteTerminalReadIsCancellable`](../../internal/auth/manual_test.go) guards this behavior.

### Refresh transaction

[`RefreshTransport`](../../internal/auth/transport.go) renews tokens shortly before their reported expiry. Unknown-expiry access-only credentials remain usable without proactive refresh; refresh-only credentials renew before use. `NamespacedRESTConfig.FreshOAuthToken` exposes the same lifecycle to callers that need a token outside an HTTP RoundTrip.

```text
request needs refresh
  -> join one in-process refresh
  -> acquire canonical source lock -> reload current tokens
  -> adopt another invocation's fresh generation, or:
       check store writable -> refresh -> persist -> expose token -> unlock
```

`WireTokenPersistence` chooses the highest-priority layer defining the effective stack, even if a lower shadowed layer contains OAuth fields. Explicit config selection stays authoritative. It freezes the resolved storage policy and the source/owner/field/destination binding. Reload and write verify that binding, including captured TLS bytes. A concurrent server/proxy/trust change cannot adopt the rotated credential.

Persistence compares the previous refresh generation against disk and accepts an identical already-written result as idempotent success. It never overwrites a newer login. A successful exchange is withheld from protected requests until persistence succeeds. A failed write retains one pending generation and retries its persistence without spending the old refresh token again. Missing or unavailable bound keychain data cannot prove another generation won, so it also retains pending state. This state is process-local: a crash between server-side rotation and durable save can still require login again.

Refresh respects cancellation before acquiring the lock/starting the exchange. Once exchange begins it detaches from request cancellation, because abandoning a consumed rotating token would lose the credential. A valid response requires nonempty access and refresh tokens; nonblank expiries must be RFC3339. Reusing the same refresh token is supported. Malformed responses with a recoverable nonempty refresh generation persist forced-stale recovery state, then block the observing transport. With no usable generation, that transport blocks without retrying the consumed token.

## Request transport on host and WebAssembly

Both client stacks place [`httputils.WireTransport`](../../internal/httputils/wire.go) innermost, beneath auth, logging, retry, and caller metadata. New clients must reuse `httputils.NewClient`/`NewDefaultClient`, a configured client-go transport, or a shared client built from them. A bare `http.Client` bypasses this boundary.

### Native transport and middleware

Direct `httputils` clients use a standard transport with TLS, environment proxy support, connection reuse, a bounded client timeout, logging, user-agent, and retry for rate limiting/transient failures. Selected Grafana credentials are attached by the caller or REST-config stack; a default direct client does not invent them. `ClientOpts` allows explicit TLS, timeout, redirect policy, middleware, and retry selection.

The REST-config path wraps its wire transport with optional payload logging, OAuth refresh when selected, request logging, retry, and caller-ID stamping. Client-go supplies its selected token/Basic layer and user agent. The direct path and REST path share middleware types but need not have identical stacks.

Ordinary logging records method, URL, and status. Opt-in `--insecure-log-http-payload` dumps full requests/responses, including credentials; it sits near the wire so headers added by outer layers are visible. Payload dumping buffers non-event-stream bodies and therefore sacrifices their streaming.

### Rate limiting and bounded work

Client-go resource requests use a configured rate limiter. Constructing an HTTP client with `rest.HTTPClientFor` alone does not install that limiter. The [resource pipeline](resource-model.md#concurrency-limits) separately bounds how many operations it schedules.

### WebAssembly host boundary

In the `wasip1` build, the guest has no outbound sockets. [`wire_wasip1.go`](../../internal/httputils/wire_wasip1.go) replaces the innermost transport with imports from the host's `gcx_http` module. Auth selection, request construction, and outer middleware still execute in the guest; DNS, TLS, proxy handling, HTTP framing, and network policy belong to the host. Guest `ClientOpts.TLSConfig` and client-go TLS settings do not control the host connection. A host must enforce the trust policy of its deployment.

The host owns exchange handles and copies guest memory during each import. It must never call back into the guest while an import is active: re-entry can corrupt the Go runtime's active stack. The guest polls response readiness so other goroutines can run, then streams the response body. Closing the response body releases its handle; callers must close bodies even after EOF. Request bodies are buffered before handoff. The detailed ABI and error contract lives beside the imports.

Native and `wasip1` implementations must evolve together. A library cloning `http.DefaultTransport` can lose its registered host protocols, so gcx clients must pass through `WireTransport`. The preinitialized reactor also reloads command-time environment/host values in [`preinit_wasip1.go`](../../cmd/gcx/preinit_wasip1.go); package initialization saw the snapshot environment.

When adding an API operation, put protocol behavior in its client and expose only the operation-specific interface the pipeline needs. Reuse selected auth, source-bound persistence, and the shared wire boundary instead of building a second credential or transport path.
