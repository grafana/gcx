# Auth token for local tools

**Status**: open
**Implementation**: [`cmd/gcx/auth/token.go`](../../cmd/gcx/auth/token.go)

## Summary

This RFC adds an experimental command, `gcx auth token [CONTEXT_NAME]`. The command prints one JSON object with `auth_method`, `base_url`, `token` and `expires_at` for a context. Before it prints the object, it refreshes the token through the existing OAuth lifecycle of gcx. A local tool can then call the Grafana API of that context with the user's own gcx login.

## Motivation

A local tool that calls a Grafana API for a user needs a credential. Today, that credential is usually a service account token. An administrator must create the token, and the token is a long-lived secret that the user copies into the tool.

gcx already holds a short-lived credential for each user who runs `gcx login`. The login stores an OAuth access token and a rotating refresh token. When the access token is near its expiry, gcx refreshes it on the next request. Then gcx writes the new refresh token back to the configuration.

Other programs have no safe way to use this login. A program that reads the configuration file fails when the credential is in the OS keychain. A program that refreshes the token itself, and does not write the result back, consumes the refresh token that gcx holds. The next refresh by gcx then fails, and the user must run `gcx login` again.

Two examples of a local tool:

- A local CLI calls the API of a Grafana app plugin, with the permissions of the user who runs it.
- A local MCP client connects to the same stack as gcx. <https://github.com/grafana/gcx/issues/1482> asks for a supported contract for this case. This command can be one part of that contract.

## Scope

In scope:

- The `gcx auth token` command, marked experimental.
- Contexts that use OAuth from `gcx login`, and contexts that use a token.
- One finite JSON result.

Out of scope:

- Credential plugins, <https://github.com/grafana/gcx/issues/913>. That issue is the reverse direction, where gcx gets a token from another program.
- Token revocation, <https://github.com/grafana/gcx/issues/942>.
- A local proxy server that adds the credential to the requests of a caller.
- The Grafana Cloud token from `gcx cloud login`.
- Contexts that use basic authentication, mTLS or no authentication.

## User experience

An OAuth context gives the token, its expiry and the base URL of the CLI proxy:

```shell
$ gcx auth token prod
{
  "auth_method": "oauth",
  "base_url": "<proxy-endpoint>/api/cli/v1/proxy",
  "token": "gat_…",
  "expires_at": "2026-12-06T19:00:00Z"
}
```

A token context gives the server URL, and `expires_at` is `null`:

```shell
$ gcx auth token on-prem
{
  "auth_method": "token",
  "base_url": "https://grafana.example.com",
  "token": "glsa_…",
  "expires_at": null
}
```

Without `CONTEXT_NAME`, the command uses the context from `--context` or `GCX_CONTEXT`, or the current context. Environment overrides apply, as in `gcx api`. For example, if `GRAFANA_TOKEN` is set, the command prints that token with `auth_method` `token`.

A script appends a stack-relative path to `base_url`, as `gcx api` does:

```shell
creds=$(gcx auth token prod) || exit 1
token=$(jq -r .token <<<"$creds")
base_url=$(jq -r .base_url <<<"$creds")
curl -fsS -H "Authorization: Bearer $token" "$base_url/api/health"
```

This example is provisional until unresolved question 2 is answered. The CLI proxy can require headers other than `Authorization`.

A context with basic authentication gets an error and no credential. In human mode, stdout is empty and the error goes to stderr:

```text
$ gcx auth token lab
Error: Authentication failed

Context "lab" uses basic authentication. gcx auth token needs an OAuth login or a token.

Suggestions:
  Log in with OAuth: gcx login lab --oauth
```

In agent mode, the same error is one `gcx.error` document on stdout. The exit code is 3 in both modes.

## Technical design

### Flow

The command calls no namespaced API, so it does not resolve the namespace. It loads the configuration with `LoadConfigTolerant` and runs the offline checks of `Context.Validate` through a new variant, `ValidateWithoutNamespace`. One of these checks is `server is required`. The command then selects the authentication method with `EffectiveGrafanaAuthMethod()`, as the assistant provider does. A basic, mTLS or unauthenticated context then fails before any network call. A token context also makes no network call.

For an OAuth context, the command builds the REST config of the context with a new variant of `ToRESTConfig`. This variant skips namespace resolution, which sends whoami and `/bootdata` requests when `stack-id` is 0. Next, the command calls `WireTokenPersistence`, which connects the OAuth transport to the lock, the reload and the compare-and-swap write of the configuration file. The command then asks the transport for a fresh credential through a new, expiry-aware variant of `FreshOAuthToken`.

```mermaid
sequenceDiagram
    participant Tool as Local tool
    participant Cmd as gcx auth token
    participant RT as OAuth refresh transport
    participant Cfg as Configuration file
    participant Proxy as Proxy endpoint
    Tool->>Cmd: run
    Cmd->>Cfg: load the context
    Cmd->>RT: fresh credential
    alt token expires within 5 minutes
        RT->>Cfg: lock and reload
        Note over RT,Cfg: If another process refreshed first, use its tokens
        RT->>Proxy: POST /api/cli/v1/auth/refresh
        Proxy-->>RT: new tokens
        RT->>Cfg: compare-and-swap write, then unlock
    end
    RT-->>Cmd: token and expiry
    Cmd-->>Tool: one JSON object on stdout
```

This is the same lifecycle that `gcx api` uses. The command builds the HTTP client of the context first, so the refresh request uses the TLS settings of the context. Two processes that refresh at the same time do not both consume one refresh token. The configuration keeps the newest refresh token.

### Output

| Field | Type | Meaning |
| --- | --- | --- |
| `auth_method` | `"oauth"` or `"token"` | The authentication method of the context, as in its `auth-method` setting. |
| `base_url` | string | The URL that a stack-relative path is appended to. It is the same `Host` that `gcx api` uses. |
| `token` | string | The bearer token for `base_url`. |
| `expires_at` | string or `null` | The token expiry in RFC 3339, or `null` when gcx does not know the expiry. |

For an OAuth context, `base_url` is `<proxy-endpoint>/api/cli/v1/proxy`. For a token context, it is the `server` of the context. `expires_at` is always `null` for a token context.

The command refreshes an OAuth token that expires within 5 minutes before it prints the token. This is the threshold that the transport uses for every gcx request. If gcx has no expiry for an OAuth token, the transport does not refresh it, and the command prints it with `expires_at` `null`. A caller that runs for longer than the remaining lifetime runs the command again. A caller that gets a 401 response runs the command once more. If the command gives the same token, the login is not valid, and the user must run `gcx login` again. Unresolved question 3 asks whether the command needs a way out of these cases.

The only output format is `json`, in human mode and in agent mode. The reader of this output is a program, so the table default of other finite views does not apply. The command pins the default with `PinDefaultFormat`, as `gcx resources pull` does. It also hides every other format with `HideFormat` and rejects it, as `gcx resources pull` does for `agents`, so `--help` lists only `json`. `--json` and `--jq` work as in other finite commands.

This rule has two reasons. First, the `agents` codec writes a payload larger than `GCX_AGENT_SPILL_BYTES` to a file in `$TMPDIR`, and stdout gets a reference to that file. The command must never write the token to a file, and stdout must always hold the object. Second, `PinDefaultFormat` marks `-o` as a file or buffer format, not as the stdout format. In agent mode, an error then goes to stdout for every `-o` value, so `-o yaml` gets a JSON error on stdout. But [errors](../design/errors.md) sends an error after an explicit human format to stderr.

The object is the domain response, with no `type` or `schema_version` envelope, as [output](../design/output.md) gives for JSON results. The command declares the `finite` output class and `agent.token_cost: small`.

The `auth` group and `auth token` both carry the three experimental signals of the [naming guide](../design/command-naming.md). These are the `[experimental]` short description, the preamble in the long description, and `agent.stability: experimental`.

The command stays experimental for two reasons. An OAuth token works only through the CLI proxy, and the CLI proxy is not meant for callers other than gcx. Also, the output for an OAuth context will change when Grafana has native OAuth.

### Errors

The command uses the summary vocabulary in [errors](../design/errors.md) and adds no summary.

| Case | Summary | Exit code |
| --- | --- | --- |
| A context with basic authentication or mTLS | `Authentication failed` | 3 |
| A context with no authentication | `Authentication failed` | 3 |
| An OAuth access token that needs renewal, with no refresh token or an expired one | `Authentication failed` | 3 |
| A context that fails an offline check of `Context.Validate`, for example a context with no `server` or with an undefined stack | `Invalid configuration` | 1 |
| A `base_url` that is not an absolute `http://` or `https://` URL, for example from a `server` with no scheme | `Invalid configuration` | 1 |
| `CONTEXT_NAME` and `--context` together | `Invalid command usage` | 2 |
| `-o` with a format other than `json` | `Invalid command usage` | 2 |

A basic or mTLS context has no bearer credential, and this command requires one. That is a missing credential, so the summary is `Authentication failed` with exit code 3, as for a context with no authentication. A context with no `server` has a credential but no base URL. That is a missing setting that is not a credential, so the summary is `Invalid configuration`. The refresh errors use the existing converter, which suggests `gcx login`. Other refresh failures also use the existing converters, for example `Network error` or `Keychain locked`.

`gcx login` also rejects a positional context together with `--context`. It uses the summary `conflicting context specification`, which is not in the vocabulary, and exit code 1. This command does not copy that behaviour. It reports the pair as `Invalid command usage` with exit code 2, as [errors](../design/errors.md) requires. Every case gives a suggestion. The command never writes a partial credential to stdout.

### Placement and name

The [naming guide](../design/command-naming.md) asks for `gcx <area> <noun> <operation>`. An area without a meaningful noun can use `<area> <operation>`. This RFC proposes a new `auth` area. <https://github.com/grafana/gcx/issues/942> proposes `gcx auth revoke` in the same area. `gcx login` stays a top-level command, under the bootstrapping exception of the guide.

[Login & Config Consolidation](2026-04-23-login-config-consolidation.md) removed an earlier top-level `gcx auth` group in its section 6. Its reason was that the boundary between that group, `gcx config` and `gcx setup` was not clear. The new `auth` area has a narrower boundary. It holds only commands that use or end an existing login, and this RFC proposes no `gcx auth login`. If maintainers choose the `auth` area, the two RFCs get `Amends` and `Amended by` links, as the [RFC README](README.md) requires.

`token` is not in the verb vocabulary of the guide. The name follows `gh auth token`. The guide asks for maintainer review of a new verb, so the name is the first unresolved question below. If maintainers decline it, the form that the guide allows is `gcx auth token get [CONTEXT_NAME]`.

gcx already has `gcx k6 auth token`, which prints a k6 API token as raw text. This command also gives `base_url` and `expires_at`, so its output is a JSON object. The two commands use the same leaf name for different credentials and different output classes.

`CONTEXT_NAME` is positional because the context is the subject of the command. `gcx login [CONTEXT_NAME]` and `gcx config use-context [CONTEXT_NAME]` use the same argument.

### Secret handling

The command prints a raw secret on purpose, like `gcx config view --raw`. It writes the token only to stdout, and never to a spill file. It adds no log line and no telemetry attribute that holds the token. When stdout is a terminal, the command also writes a warning to stderr, as `gcx k6 auth token` does. In agent mode, gcx treats stdout as a pipe, so the warning does not show. The `agent.llm_hint` of the command tells an agent to pipe stdout into the tool that needs it and not to print the output.

## Drawbacks

- The command prints a secret to stdout. Terminal scrollback, CI logs and the transcript of an agent harness can capture it.
- An OAuth token works only through the CLI proxy, and the CLI proxy is not meant for callers other than gcx. This command gives such callers a token for it. A caller must use `base_url`, not the server URL of the context.
- A process that runs as the user can already call the API with `gcx api`. This command also lets that process take the token itself, including a token that gcx keeps in the OS keychain.
- The output has no TLS settings. A caller of a context with a custom CA, or with TLS verification turned off, must configure TLS itself.

## Rationale and alternatives

- `gcx config get-credentials [CONTEXT_NAME]`, in the existing `config` group. This adds no area. But `gcx config view` redacts secrets by default, and this command never does. It also puts the command apart from the proposed `gcx auth revoke`.
- An exec-credential output, like the `ExecCredential` type of kubectl. This format is more general. But it adds a Kubernetes envelope that other callers do not need, and it has no field for the base URL.
- Callers that read the configuration file. This needs no gcx change. But it fails with keychain storage and breaks refresh-token rotation, as the motivation explains.
- A local proxy server that adds the credential. No secret leaves gcx. But the user must start and keep a long-running process, and the machine gets one more network listener.

## Prior art

- `gh auth token` prints the token as plain text, with no expiry. If the token supports refresh and is near expiry, the command refreshes it first.
- `gcloud auth print-access-token` refreshes a token that expires within 5 minutes, then prints it as plain text.
- `az account get-access-token` prints a JSON object with the token and its expiry. The token is valid for at least 5 minutes.
- A kubectl credential plugin prints an `ExecCredential` object with a token or a client certificate, and an optional expiry. client-go keeps the credential until the expiry or a 401 response.

This design takes its name from `gh` and its JSON object with an expiry from `az`. Its 5-minute refresh threshold is the same as the window of `gcloud` and the minimum lifetime of `az`.

## Unresolved questions

1. The name and placement. The options are a new `auth` area with a `token` leaf, `gcx auth token get`, or `gcx config get-credentials`. `gcx k6 auth token` already uses the `token` leaf with raw output. The two `auth` options restore the top-level `auth` group, which [Login & Config Consolidation](2026-04-23-login-config-consolidation.md) removed. A maintainer decision resolves this question.
2. The headers that the CLI proxy requires from a direct caller. gcx sends `Authorization: Bearer`, a `User-Agent` and `X-Grafana-Caller-Id: gcx` on every request. When the context has a non-zero `org-id`, gcx also sends `X-Grafana-Org-Id`. If the proxy requires a header other than `Authorization`, the output gets a `headers` object. `X-Grafana-Caller-Id: gcx` attributes a request to gcx, so that object must not copy it. `gcloud` documents a similar case. Some Google APIs need an `X-Goog-User-Project` header together with the token. An answer from the proxy owners resolves this question.
3. A forced refresh, or a longer minimum lifetime. The command refreshes only when the token has 5 minutes or less left. In two cases, a caller that runs the command again gets the same token. In the first case, gcx has no expiry for the OAuth token. In the second case, the server rejects the token with a 401 response before its expiry. A caller with a long job also has no way to ask for more time. A flag that forces a refresh, or a flag for a minimum lifetime, solves these cases. `gcloud auth print-access-token` has a `--lifetime` flag, but only for service account impersonation. A maintainer decision on such a flag resolves this question.

## Future possibilities

- `gcx auth revoke`, <https://github.com/grafana/gcx/issues/942>, in the same area.
- Credential plugins, <https://github.com/grafana/gcx/issues/913>.
- The MCP flow of <https://github.com/grafana/gcx/issues/1482>, built on the same expiry-aware accessor.
- Native OAuth in Grafana. The command can then print the native access token. This changes the output for an OAuth context, which the experimental status allows.

## Terminology

- **CLI proxy.** The endpoint at `<proxy-endpoint>/api/cli/v1/proxy` that forwards an OAuth request from gcx to the stack.
- **Proxy endpoint.** The `proxy-endpoint` URL of an OAuth context. It serves the CLI proxy and the token refresh.
- **OAuth context.** A context with a login from `gcx login`, which stores an access token and a refresh token.
- **Token context.** A context with a bearer token in its `token` field, for example a service account token.
