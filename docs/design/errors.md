# Errors and outcomes

Choose the operation's outcome before rendering its diagnostic. A person, a pipe and an identified agent must receive an agreeing process status and an explanation appropriate to the selected protocol. [Output](output.md) owns protocol selection and framing; [safety](safety.md) owns confirmation, previews and permission to proceed.

## Map the outcome to an exit code

Use the shared taxonomy for new commands and converters. A nonzero status describes the outcome, not its presentation: selecting JSON does not change a usage error into a general error.

| Code | Constant | Meaning |
| --- | --- | --- |
| 0 | `ExitSuccess` | The command completed without errors. |
| 1 | `ExitGeneralError` | General, API, network, configuration or business-logic failure. |
| 2 | `ExitUsageError` | Invalid selectors, unknown commands, bad or conflicting flags or positional arguments, or missing required inputs. |
| 3 | `ExitAuthFailure` | Missing or rejected credentials, or insufficient permission. |
| 4 | `ExitPartialFailure` | Some resources or mutation stages succeeded and others failed; also lint reports containing violations. |
| 5 | `ExitCancelled` | The invocation stopped early through interruption, context cancellation, confirmation cancellation or server-reported cancellation. |
| 6 | `ExitVersionIncompatible` | An unsupported Grafana version was detected (older than Grafana 12). |

The executable reference is `gcx help exit-codes`, generated from the ordered `ExitCodes()` reference beside the [constants](../../internal/gcxerrors/exitcodes.go). Set `DetailedError.ExitCode` in the [converter](../../cmd/gcx/fail/convert.go) when the outcome differs from the default, exit 1. Commands returning an already-emitted result carry its status through `gcxerrors.EmittedError`.

Cobra flag parsing and positional validation use `UsageError`, the summary `Invalid command usage`, the expected command usage and a suggestion to run that command with `--help`. Unknown commands and missing required flags also exit 2. Keep `SilenceUsage: true` so Cobra does not print a second usage message. A malformed resource selector is usage error 2; a valid selector for a resource type or API version the server does not serve is `Endpoint not available`, exit 1.

Classify the cause rather than copying an HTTP status into a generic error. Missing credentials and insufficient permission need different recovery, even though both exit 3. A service outage during credential discovery remains an API or network failure. A missing non-credential setting remains a configuration failure. Preserve the narrower released mappings covered by the [converter](../../cmd/gcx/fail/convert.go) and its [HTTP status](../../cmd/gcx/fail/httpstatus_test.go), [discovery](../../cmd/gcx/fail/sm_discovery_test.go) and [integration tests](../../cmd/gcx/fail/error_integration_test.go).

A new declined confirmation exits 5. The confirmation helper returns `(false, nil)` and the caller assigns that status. Preserve released success-on-decline behavior until a deliberate compatibility change updates both output and status tests; do not copy it into new commands. Closed stdin is a confirmation error, separate from a negative answer. See [cancellation and retry](safety.md#cancel-or-retry-safely).

## Route the error for this protocol

With agent defaults, a finite command reports its outcome in one JSON value on stdout. Human diagnostics go to stderr. A pipe by itself changes neither rule. Explicit field selection, jq, and file-producing operations have the routing and framing described below.

| Invocation | stdout on failure | stderr on failure | Status |
| --- | --- | --- | --- |
| `gcx --agent=false --invalid-flag` | Empty | Human diagnostic and `--help` suggestion | 2 |
| `gcx --agent --invalid-flag` | One `gcx.error` JSON document | No duplicate error | 2 |

A human diagnostic separates the summary, details and recovery:

```text
Error: Invalid command usage

unknown flag: --invalid-flag

Suggestions:
  gcx --help
```

The same failure uses this machine envelope (optional diagnostic fields are omitted here):

```json
{"type":"gcx.error","schema_version":"1","error":{"summary":"Invalid command usage","exitCode":2}}
```

| Error field | Type | Required | Meaning |
| --- | --- | --- | --- |
| `summary` | string | yes | The `DetailedError` summary. |
| `exitCode` | integer | yes | Agrees with the process status. |
| `details` | string | no | Context, including the parent error when no explicit details exist. |
| `suggestions` | string array | no | Actionable recovery steps. |
| `corrections` | object array | no | Ranked safe invocations for command or flag typos. Each has `command` and an optional `hint`. |
| `docsLink` | string | no | Relevant documentation. |

The point of failure determines which flags the process reporter can use:

- **Before persistent pre-run** (flag parse or arg validation): routing follows the active mode. For example, `gcx --agent providers list -o yaml extra` writes a JSON usage error on stdout, while `gcx --agent=false resources edit -o json` with a missing argument writes to stderr. Both exit 2.
- **After persistent pre-run**: an explicit `--json` requests an in-band error in either mode; in agent mode, an explicit human stdout format such as `-o yaml` routes errors to stderr. Artifact format/path flags do not change error routing. In human mode, `-o json`, `-o agents`, or `--jq` alone still routes process-level failures to stderr.
- **Explicit `--jq`**: bare `--jq` or `-o json --jq` can write values before evaluation fails, then report the error (stdout in agent mode, stderr in human mode). Consumers must check process status even after reading values. See [jq framing and buffering](output.md#transform-the-result-with-jq).
- **Single-document guarantee**: serialize a finite document before writing stdout; if writing stdout fails, fall back to stderr. A command that already emitted its complete result (including errors) returns `gcxerrors.EmittedError` so the reporter never appends a second document.

Before a stream opens or file production begins, a command fails through ordinary error routing. Once a stream opens, report its outcome in the terminal event; once an artifact command reports produced files, include partial failures in its receipt. See [output protocols](output.md#declare-the-output-protocol), the [routing predicate](../../internal/output/errors.go), the [error serializers](../../internal/gcxerrors/json.go), and the [process reporter](../../cmd/gcx/main.go).

### Offer safe correction invocations

Corrections preserve the original context, flags, and arguments. Credential
flag values, headers, and request bodies use `<redacted>`, including values
passed with registered short flags. Corrections remove user information from
URLs. If a value can contain URL credentials and the CLI cannot safely
identify the user information, the correction replaces the full value with
`<redacted>`. Restore any necessary credentials before you run a correction. Quoting
follows the current platform. Windows corrections use PowerShell quoting.

Omit complete corrections for config commands because positional values can
contain credentials. Root flag failures also omit them because the target
command can be unresolved. Human diagnostics carry the equivalent recovery
text in `suggestions`.

## Represent partial results and mutation summaries

Partial success must preserve both what completed and what failed. Resource operations return `PartialFailureError` when failures remain under the default `--on-error=fail` policy. Mixed resource outcomes exit 4. A single mutation can also be partial: if a write succeeds before a later stage fails, preserve its saved identity and stage outcomes rather than suggesting that no write occurred.

When a finite operation returns items and an error, use the fused envelope:

```json
{
  "type": "gcx.partial_result",
  "schema_version": "1",
  "items": [{"name": "saved-resource"}],
  "error": {
    "summary": "Partial failure",
    "exitCode": 4,
    "details": "One resource was saved; another failed.",
    "suggestions": ["Review retry options: gcx resources push --help"]
  }
}
```

### Choose a mutation result

New finite mutations encode structured results through `output.Options`. Use the constructors in [mutation.go](../../internal/output/mutation.go) so `type` and `schema_version` are populated.

| Constructor | Purpose |
| --- | --- |
| `NewSingleMutation(action, target)` | One target, with optional `changed`, `dry_run` and `error`. |
| `NewBatchMutation(action)` | Counts for the batch and an always-present `failures` array. |
| `NewArtifactReceipt(action, format)` | Files produced, format, counts and failures; see [artifact completion](output.md#finish-a-stream-or-artifact). |

Batch counts cover every matched target exactly once. Count successes and skips; omit zero `skipped`. Batch results and artifact receipts always include `failures` (`[]` when empty). Each failure contains `target` and `error`. Optional `source` identifies the input file and is omitted when empty; `target.name` remains the API address. File-based resource push and delete populate failure source paths. Artifact receipts omit the source when no input path exists.

`gcx.mutation_batch` and `gcx.artifact_receipt` may include `skipped_reasons`, a top-level map from reason to count, omitted when there are no skips. `summary.skipped` remains the total. Human summaries show the same reason counts that structured output exposes. Reasons include `read-only`, `not server-verified` and `not listable`. Optional fields are additive within schema version `1`; consumers must tolerate them.

Human codecs render the command's summary on stdout, with progress and advisory diagnostics on stderr. Agent results include enough failure detail to explain the outcome without stderr. A command that has emitted its complete failure result returns `gcxerrors.EmittedError` to prevent a second document and preserve its nonzero status. The shared family does not add success arrays for `-v` or `-o wide`.

These shapes do not replace released result contracts incidentally. Use the shared family for new operations; preserve existing provider envelopes through an explicit compatibility decision. The [agent conformance tests](../../cmd/gcx/root/agentconformance_test.go) check declared result protocols.

### Retain applied identities when requested

`resources push --include-successes` adds `successes` to JSON, YAML and agents results for real writes. Without it, retain success counts only. Each receipt comes from the existing API write response and contains `action` (`created` or `updated`), `requested` (input kind and name), and `target` (`kind`, `name`, `uid` and `namespace` when available). Optional `source` identifies the input file, as it does for failures. References contain no resource body.

Skipped operations produce no applied identity references, and a dry run reports `planned` instead (see below). Neither do API responses without a resource name. When requested but none are available, `successes` is an empty array. If an abort follows a successful write, retain completed references and report partial failure. Entries follow completion order rather than input order. Large agents results use the spill receipt and file described in [output](output.md).

### Preview a push with `planned`

`resources push --dry-run` adds a top-level `planned` array to `gcx.mutation_batch`, regardless of `--include-successes`; it is omitted otherwise. Each entry has the shape of a `successes` entry: `action` (`created` or `updated`), `requested`, `target` and optional `source`. For `created`, `target.name` is the name returned by the server's dry run, and is empty and omitted when the server could not verify the change (the `not server-verified` path); for `updated` it is the existing remote name, which can differ from the requested name when matched by natural key. Entries are sorted by kind, requested name and source. Resources pushed through the envelope path (currently the assistant watcher) have no entry. Human text output prints one `would create` or `would update` line per entry before the summary.

### Mutation example

A batch reports completed work, a failed input and a skip in the same document:

```json
{
  "type": "gcx.mutation_batch",
  "schema_version": "1",
  "action": "pushed",
  "summary": {"succeeded": 2, "failed": 1, "skipped": 1},
  "skipped_reasons": {"read-only": 1},
  "failures": [{
    "target": {"kind": "dashboard", "name": "revenue-overview"},
    "error": "409 conflict: resource modified server-side",
    "source": "./manifests/dashboard.yaml"
  }]
}
```

A dry run adds `planned`, one entry per resource a real push would write:

```json
{
  "type": "gcx.mutation_batch",
  "schema_version": "1",
  "action": "pushed",
  "summary": {"succeeded": 0, "failed": 0, "skipped": 2},
  "skipped_reasons": {"not server-verified": 2},
  "planned": [
    {
      "requested": {"kind": "AlertRule", "name": "rule-1"},
      "action": "updated",
      "target": {"kind": "AlertRule", "name": "rule-1"},
      "source": "./manifests/rule-1.json"
    },
    {
      "requested": {"kind": "AlertRule", "name": "rule-2"},
      "action": "created",
      "target": {"kind": "AlertRule"},
      "source": "./manifests/rule-2.json"
    }
  ],
  "failures": []
}
```

## Write an actionable diagnostic

Use [DetailedError](../../internal/gcxerrors/detailed.go) for errors reaching the common renderer:

```go
type DetailedError struct {
    Summary     string
    Details     string
    Parent      error
    Suggestions []string
    DocsLink    string
    ExitCode    *int
}
```

The required summary says what failed in one line. Details carry the service, datasource, query language, operation, version, counts and identifiers. Every `DetailedError` should include at least one actionable suggestion. Suggestions must give commands the caller can run, rather than “check your configuration”; for example, `Review your configuration: gcx config view`. A `DocsLink` also adds an agent suggestion to read that page with `gcx docs get`; use trusted documentation constants, never a caller-supplied URL interpolated into a shell suggestion.

Register typed converters in `errorConverters` in [convert.go](../../cmd/gcx/fail/convert.go), matching with `errors.As`. First match wins: put specific converters before general ones. Preserve the original typed error for non-CLI callers. Include caller context, parsed server message, error code, status and trace ID when available, but render each cause once rather than repeating it in `Details` and `Parent`. Filesystem details retain the wrapped syscall's operation, path and cause. [Deduplication tests](../../cmd/gcx/fail/dedup_test.go) exercise these rules.

Distinguish a missing resource instance from a route or capability the deployment does not serve. A failed permission check does not prove a resource or plugin is absent. Give recovery for the credential or permission that actually failed; do not suggest replacing the caller's token when the rejected credential belongs to a datasource. Name a required permission only when the response or operation contract establishes it. Product-specific mappings belong with their [converter tests](../../cmd/gcx/fail/convert_notfound_test.go), not a second inventory in this guide.

Keep response bodies readable without changing the underlying error classification. The shared HTML helper replaces an HTML body with status and caller context; it does not truncate non-HTML messages. Typed transport errors retain their `Error()` text, raw byte protocols retain their body, and query errors embedded in successful HTTP responses retain their query-specific handling. See the [HTML tests](../../cmd/gcx/fail/html_test.go) for these boundaries.

### Summary vocabulary

Error summaries in `cmd/gcx/fail/` MUST use the following vocabulary. Adding a summary requires a PR amending this table. Use `gcxerrors.Summary*` constants; counts and operation-specific details belong in `Details`.

| Summary | When to use |
|---|---|
| `Invalid command usage` | Wrong flags, conflicting flags, missing required args or flags |
| `Invalid configuration` | The configuration cannot be parsed or resolved, or a required setting is missing. |
| `Authentication failed` | Credentials are missing, expired or rejected. Identify the credential that failed and how to replace it. |
| `Keychain locked` | The OS keychain answers, but it is locked or the current session cannot unlock it, so gcx cannot store or use the credential |
| `Keychain unavailable` | The OS keychain cannot be reached, so gcx cannot store or use the credential without an explicit plaintext-storage opt-out |
| `OS credential store access is restricted` | The credential store is available, but the current execution session cannot write to it |
| `Authorization failed` | The credential lacks the required permission. Point to the relevant role or scope, including when a datasource reports a downstream denial. |
| `Resource not found` | 404 or client-side not-found detection |
| `Resource conflict` | An optimistic lock failed or the API reported a conflict whose cause cannot be identified more precisely. |
| `Invalid stack request` | The stack service identified invalid arguments in a create or update request. |
| `Invalid query` | The datasource rejected the query or its parameters. Classify a downstream permission denial as authorization failure. |
| `Query blocked` | A cost guard stopped the query before execution. Explain the estimate or missing information and how to narrow the query. |
| `Unsupported Grafana version` | The Grafana server is older than gcx supports (exit code 6) |
| `Partial failure` | Some batch operations failed, or a mutation saved a write before a later stage failed (exit code 4); preserve counts or saved identity in details |
| `Network error` | Connection refused, DNS failure, server unreachable, timeouts |
| `API error` | The backend rejected the request and no more specific converter applies. |
| `Endpoint not available` | The deployment does not serve the requested route, resource type or API version. |
| `Operation cancelled` | The user cancelled (exit code 5): Ctrl-C or another context cancellation, or Cancel on a browser login's consent page |
| `File not found` | A local file or directory does not exist |
| `Invalid path` | A local path is not valid for the operation |
| `File access denied` | The OS denied access to a local file or directory |
| `Unexpected error` | Catch-all — no typed converter matched |

Converters in `cmd/gcx/fail/` MUST set `Summary` to a `gcxerrors.Summary*` constant from [summaries.go](../../internal/gcxerrors/summaries.go), one per table row. The fallback always uses `Unexpected error` and puts the full message in `Details`; it never derives a summary from text.

Tests in `cmd/gcx/fail/` parse non-test sources to require constants or package-level helpers whose every return is a constant; string literals, formatting and concatenation fail with the file and line. Drift tests keep the constants, `gcxerrors.Summaries()` and this table identical in both directions, and converter tests check their output vocabulary. An existing `DetailedError` passes through unchanged; summaries constructed outside `cmd/gcx/fail/` are outside this policy's enforcement.

## Distinguish hints, verbosity and sensitive debugging

A successful command can write advisory hints to stderr at any verbosity. Determine the outcome from the process status and the command's result protocol. The output guide owns [hint emission and framing](output.md#keep-diagnostics-out-of-the-result).

The root `--verbose` / `-v` flag controls `slog` output on stderr:

| Flags | Threshold | Diagnostic detail |
| --- | --- | --- |
| None | Error | Hard errors. |
| `-v` | Warn | HTTP 5xx responses, transport failures and deprecation warnings. |
| `-vv` | Info | Configuration loading, discovery and authentication events. |
| `-vvv` | Debug | Every HTTP request and response: method, URL and status. |

Each `-v` lowers the threshold by four slog points, to a maximum of three flags; additional flags have no effect. HTTP 5xx and transport errors are visible at `-v`. Ordinary HTTP request and response summaries need `-vvv`.

`--insecure-log-http-payload -vvv` additionally dumps complete request and response headers and bodies, including OAuth refresh exchanges and headers added by outer transports. The labels are `http request dump` and `http response dump`. This applies to provider and Kubernetes resource transports. Use it only when request summaries are insufficient; transport-specific framing and refresh behavior belong with the implementation.

Payload dumps contain credentials, including `Authorization` headers. Treat them as sensitive and do not paste them into public issues or logs.

Requests with signed download URLs must mark their sensitive query strings with
[`secrets.WithRedactedURLQuery`](../../internal/secrets/url.go). HTTP logging and
retry transports render those query strings as `?REDACTED` in URL fields, payload
dumps, and errors at every verbosity. The request sent to the server keeps its
signed query. Redacted errors retain their cause for cancellation handling.
