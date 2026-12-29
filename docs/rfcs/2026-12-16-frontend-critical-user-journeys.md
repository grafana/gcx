# Critical user journeys in gcx

**Status**: open

## Summary

Add an experimental `gcx frontend journeys` group (`list`, `get`, `create`, `update`, `query`, scoped by `--app`) for critical user journeys (CUJs) on a configured Grafana Cloud stack. Developers can query a saved journey, a local YAML/JSON edit, or inline `--step` flags over the same time range **before** changing the definition their team uses.

**Decision requested from gcx maintainers:** confirm placing `--app`-scoped journey commands in a sibling `gcx frontend journeys` noun group (matching `gcx frontend sessions get --app <app>`) rather than compound verbs under `gcx frontend apps`. No change to the general naming rules is proposed.

## Motivation

A team adds a payment step to checkout. Did fewer sessions finish checkout, or did the team change what counts as a completion? Editing the shared journey first makes that question harder to answer: Frontend Observability recalculates past results using the current definition.

Today `gcx frontend sessions get` can explain one session. `gcx datasources pinot query` can aggregate many sessions, but callers must translate the journey into SQL and reproduce the counting rules. People and agents need a way to test a change without writing SQL or saving a second journey.

## Scope

The first release covers manually authored journeys, all five step types, and three views: step progression, whole-journey metrics and conversion over time. It targets Faro Web SDK applications with the Frontend Observability columnar backend enabled. HTTP steps require tracing instrumentation. During public preview the backend retains 30 days of data and does not support label-based access control.

The commands do not enable the backend, change instrumentation, delete journeys, generate suggestions or introduce a new manifest kind. Listing retrieves definitions only. It does not issue a telemetry query per journey to reproduce the overview cards.

## User experience

### Compare an edit before sharing it

The examples use the selected context. Pass `--context` to select another stack. Suppose the app is `shop-42` and the list returns journey `17`.

```sh
# Find the app and export the current journey.
gcx frontend apps list
gcx frontend journeys list --app shop-42 --search checkout
gcx frontend journeys get 17 --app shop-42 -o yaml > checkout.yaml

# Use one end time for both 24-hour queries.
end=$(date -u +%Y-%m-%dT%H:%M:%SZ)
gcx frontend journeys query 17 --app shop-42 --since 1d --to "$end"

# Insert the payment step shown below into checkout.yaml. Keep its window.
gcx frontend journeys query --app shop-42 -f checkout.yaml --since 1d --to "$end"

# Check the replacement, then confirm the shared change at the prompt.
gcx frontend journeys update 17 --app shop-42 -f checkout.yaml --dry-run
gcx frontend journeys update 17 --app shop-42 -f checkout.yaml
```

`journeys query -f` (and inline `--step`) reads real telemetry but never saves the journey. `journeys update --dry-run` checks the proposed write against the current definition but never queries telemetry. Neither checks that the server will accept a write.

### Create or query a journey from scratch

For quick ad-hoc queries or simple journeys, pass repeatable `--step` flags directly (no temp file required):

```sh
# Inspect conversion inline before creating the shared definition.
gcx frontend journeys query --app shop-42 --since 7d --view summary --window 30m \
  --step type=navigation,value=/cart \
  --step type=http_request,value=/api/payments,method=POST,result=success \
  --step type=custom_event,value=order_confirmed

# Create the same journey inline.
gcx frontend journeys create --app shop-42 \
  --name "Checkout with payment" \
  --description "From cart to confirmed order via a successful payment" \
  --window 30m \
  --step type=navigation,value=/cart \
  --step type=http_request,value=/api/payments,method=POST,result=success \
  --step type=custom_event,value=order_confirmed -o json
```

For round-tripping exports or complex definitions, save the same definition as `new-journey.yaml` and pass `-f`:

```yaml
name: Checkout with payment
description: From cart to confirmed order via a successful payment
defaultWindowSeconds: 1800
steps:
  - type: navigation
    value: /cart
  - type: http_request
    value: /api/payments
    method: POST
    resultFilter: success
  - type: custom_event
    value: order_confirmed
```

```sh
gcx frontend journeys query --app shop-42 -f new-journey.yaml --since 7d --view summary
gcx frontend journeys create --app shop-42 -f new-journey.yaml -o json

# If creation returned target.id "18", inspect its trend.
gcx frontend journeys query 18 --app shop-42 --since 7d --view trend -o json
```

### Read the funnel

Consider five sessions for the journey above. All events shown fall within the completion window.

| Events in one session | Furthest step counted |
| --- | --- |
| Cart → payment → confirmation → confirmation | Confirmation, counted once |
| Cart → confirmation | Cart, because payment was skipped |
| Cart → payment | Payment |
| Payment → confirmation | None, because the start is missing |
| Cart, opened a minute ago | Cart, still in progress |

The default `funnel` view reports:

```text
STEP  EVENT            REACHED  % OF STARTS  % OF PREVIOUS  LOST TO NEXT
1     /cart                  4          100              —             2
2     POST /api/payments     2           50             50             1
3     order_confirmed        1           25             50             0
```

Conversion is **1 of 4, or 25%**. Three starts are incomplete, but the recent cart visit still has time to finish. A loss between steps is not proof of abandonment.

## Technical design

### Command placement

- **Necessity:** extend the [Faro provider](../../internal/providers/faro/provider.go). Use `frontend journeys get` for the saved rules, `frontend journeys query` for aggregate results and `frontend sessions get` for one session's events.
- **Path:** mount a sibling `gcx frontend journeys` noun group (alias `journey`) alongside `frontend apps` and `frontend sessions`, requiring `--app <slug-id|name>` on every subcommand. This matches `gcx frontend sessions get <session-id> --app <app-id>`, keeps standard single-word CRUD verbs (`list`, `get`, `create`, `update`, `query`), and avoids two-positional-ID ambiguity (`<app> <journey-id>`).
- **Backend and wiring:** use the [Faro client](../../internal/providers/faro/client.go) for definitions (`journey_client.go`) and the [Pinot client](../../internal/query/pinot/client.go) for analytics (`journey_queries.go`). These are provider operations, not a second datasource kind or a new `gcx resources` adapter.
- **Readiness: read and analytics verified; live writes pending disposable-app test.** Definition reads (`GET /app/{id}/journeys` and `/{journeyID}`), app backend gating (`pinot` vs `loki`), and all three Pinot views (`funnel`, `summary`, `trend`) across all five step predicates have been verified against live Grafana Cloud stacks. Live `create` and `update` writes remain unverified against a disposable app with write approval (covered by fake-server contract tests and `--dry-run`). [Remaining gates](#unresolved-questions) cover maintainer placement approval and live write verification.

The [naming guide](../design/command-naming.md#distinguish-identity-from-filters-and-relationship-operands) normally scopes parent-required children under the parent resource (`list-journeys <app>`), while leaving parent-required `create` and two-ID operations open. This RFC requests maintainer confirmation for the `--app`-scoped sibling group `gcx frontend journeys` (matching `gcx frontend sessions`).

### Inputs and identity

Use the [app resolver](../../internal/providers/faro/app_resolve.go) for `--app` (slug-ID, numeric ID or display name). Reject ambiguity. Address saved journeys by positive decimal ID, not editable name. The table omits `gcx frontend journeys`.

| Operation | Input and effect |
| --- | --- |
| `list --app <app>` | Optional `--search` matches a case-insensitive substring in the name or description. Filter before `--limit` (default 50, `0` for all). |
| `get <journey-id> --app <app>` | Read one complete, editable definition. Default to YAML. |
| `create --app <app>` | Create from `-f FILE` or inline `--name`/`--description`/`--window`/repeatable `--step` flags (mutually exclusive). A name conflict must not turn into an update. Supports `--dry-run`. |
| `update <journey-id> --app <app>` | Replace an existing definition from `-f FILE` or inline flags (`--name`, `--description`, `--window`, `--step`) after confirmation. Supports `--dry-run` and long-only `--force`. Never create a missing target. |
| `query [<journey-id>] --app <app>` | Require exactly one source: positional `<journey-id>`, `-f FILE`, or repeatable `--step` (with optional `--window` and `--name`). Require a time range. Accept `--view funnel` (default), `summary` or `trend`, and `-d/--datasource` for a Pinot UID. |

### Definition files and inline `--step` flags

`create`, `update`, and `query` accept either `-f/--filename` (one YAML or JSON object; `-` for stdin) or repeatable `--step` flags (`type=<type>,value=<val>,...`, with `from`/`to` for `navigation_transition` and `method`/`result` for `http_request`), never both on the same invocation. `--window` accepts durations (`5m`, `30m`, `1h`) or positive integer seconds (`1800`). Static validation of files and flags runs before any network calls. The proposed format requires a nonblank `name` (defaulting to `"Ad-hoc journey"` for `--step` queries) and 2–10 ordered `steps`. An optional `description` can contain up to 1,024 characters. Reject unknown fields/keys, empty required values and criteria that do not belong to the step type.

| Step `type` | Match |
| --- | --- |
| `navigation` | `value` is a normalized page pattern such as `/d/*/*`. Use the recorded page identity, not a user-supplied regular expression. |
| `navigation_transition` | `fromPageId` and `toPageId` match one directed navigation event, not two unrelated visits. |
| `user_action` | `value` is the action name. |
| `custom_event` | `value` is the custom event name. |
| `http_request` | `value` is a route starting with `/` or an absolute HTTP(S) template including the host. No query string or fragment. Optional uppercase `method` and `resultFilter` of `all` (default) or `success` (2xx). |

File order is authoritative. Derive one-based positions, with the start first and the only goal last. When reading stored steps with explicit positions, sort by position before export or query. Reject gaps, duplicates, inconsistent goal markers or unsupported criteria rather than silently changing the definition.

`get-journey` exports the editable fields plus `appId`, `id` (decimal strings) and `updatedAt` when available. Accept the full export as draft or update input. Reject mismatched app or update IDs, reject a saved ID on create and strip read-only metadata before writing. A file query measures the file, never the saved ID inside it.

`defaultWindowSeconds` is a positive integer. Support the editor's 5, 15, 30, 60 and 120 minute presets and preserve valid non-preset windows.

- **New file:** creation and standalone queries default to 1,800 seconds.
- **Exported journey:** always include the effective window. A file query with a saved ID but no window fails instead of silently substituting 30 minutes.
- **Update:** replace the name and complete step list. Preserve an omitted window or description. An empty description clears it. To measure a replacement with omitted fields, query the dry run's resolved `proposed` object.

### Definition access and write safety

Load the selected stack through `providers.ConfigLoader`. Use [Grafana authentication and transport](../architecture/config-and-clients.md#destination-and-credential-selection) for both clients, with no new credential. The proposed plugin proxy mapping is GET/POST on the app's journey collection and GET/PUT on an item. Confirm routes and payloads before binding the client. Keep backend-specific fields out of `FaroApp` manifests.

Verify the [existing permission model](../sources/permissions.md#frontend-observability) applies: Viewer for reads, app write access plus reads for changes, and datasource read/query access for analytics. A dry run resolves the app and reads the target for update. It cannot establish write permission or uniqueness.

On update, read the current definition before prompting. Reject a stale exported revision when detectable and ask for a fresh export. Use a server precondition if supported; a client-side check alone cannot prevent a concurrent edit between read and write. Warn that the replacement affects everyone and changes historical results. Use [shared confirmation](../design/safety.md#choose-required-input-defaults-and-confirmation): `--force` or configured auto-approval bypasses the prompt, not validation. Agent mode alone never approves. When `-f -` occupies stdin, require explicit noninteractive approval for a real update. A declined prompt performs no write.

Creation is an explicit non-overwriting write and does not prompt. Disable [automatic retries](../../internal/retry/transport.go) for both mutations with `retry.WithoutRetries`. If the response is lost, report the outcome as unknown. Instruct the caller to list by name after creation or fetch by ID after update before deciding whether to retry.

### Query execution and completeness

Resolve `--since` with optional `--to`, or `--from` and `--to`, using the [shared time flags](../../internal/datasources/query/opts.go). Require a positive range within retention. Resolve the clock and definition once per invocation. The range selects observable events; the completion window limits how far apart matching steps can be. Do not extend the scan beyond the selected end to finish recent starts.

Verify the app is eligible for columnar queries. Use [datasource resolution](../../internal/datasources/query/resolve.go) in order: explicit UID, context `datasources.pinot`, then shared single-match discovery (no Pinot canonical suffix is registered today, so discovery does not currently write a default to config). Validate the type and reject ambiguity or a known mismatch with the app's datasource. A Pinot instance alone does not prove eligibility. Never switch the app's backend or fall back to Loki.

Compile both sources to the same fixed set of predicates. Validate numeric IDs and escape literals from saved definitions and files. Scope every scan to the app and absolute range. Exclude missing session IDs and prefilter the funnel scan to events matching at least one step. Pass `faro_pinot_events_v2` (and `faro_pinot_exceptions_v1` for summary errors) through the shared Grafana query transport. Interpolate the computed trend bucket width as a validated integer millisecond literal because the StarTree Pinot backend does not expand `$__interval_ms` server-side.

Use Pinot's `FUNNEL_MAX_STEP` with a millisecond window to compute how many consecutive steps from the start each session reached. Unrelated events may intervene. Return aggregates, not individual sessions. Query `faro_pinot_events_v2` unconditionally rather than reusing the [session command's host-based table selection](../../internal/providers/faro/session_queries.go).

| View | Result |
| --- | --- |
| `funnel` | For step `k`, sum counts at levels `k` and higher. Show reached, percent of starts, percent of previous and loss to next. Ignore level zero. |
| `summary` | Started, completed, completion percentage, incomplete (`started - completed`), p75 completion duration in seconds, distinct session/error pairs and percent of starters with an exception in the range. |
| `trend` | Bucket sessions by first start time, not completion time. Return starts, completions and percentage per bucket. Choose an interval covering the range in at most 120 buckets and return it. Mark recent results as provisional while windows can still be open. |

For p75, the proposed approximation pairs the first start and first goal in each completed session. Exclude negative or over-window spans from duration, not from completion counts. With a 30-minute window, starts at minute 0 and 40 and a goal at 45 can produce a completion but no valid first-to-first span. Verify this case against the UI.

Count errors in entrant sessions for the selected app and range. If one of four entrants records `X, X, Y` and the others record none, the count is two and the error rate is 25%. Percentages use a 0–100 scale. Use `null` for undefined rates or no valid duration samples (including `NaN` returned by Pinot when no sessions complete). A valid empty result — including zero frames returned by StarTree Pinot for empty `GROUP BY` queries — succeeds with zero counts and no trend rows.

Set explicit outer limits covering every possible result. A ten-step funnel has up to **eleven** levels including zero, more than [Pinot's default of ten rows](../../internal/providers/faro/session_queries.go). Queries emit `SET useMultistageEngine = true; SET numGroupsLimit = 5000000; SET errorOnNumGroupsLimit = true;` alongside step prefilters, but live probing showed that cluster configuration can silently ignore query-level group-limit directives. Treat those directives as advisory and additionally reject response notices, unexpected row counts, out-of-range levels, missing required columns and failed component queries rather than reporting a lower conversion rate. A multi-query summary is one result, not a batch of independent successes.

### Output and failures

All five commands use the [finite protocol](../design/output.md#declare-the-output-protocol). Use narrow tables for lists and analytics, YAML for a single definition and short mutation summaries. JSON, YAML and agent output use the same acquired data. New gcx envelopes carry `type` and `schema_version: "1"`.

- Lists include `items` with ID, name, description, step count, window and last edit when available. Return `items: []` for no matches. Use [list metadata](../design/output.md#disclose-bounded-lists-with-list_meta) only for incomplete pages, with the matching stderr hint.
- Real writes return [SingleMutation](../../internal/output/mutation.go) with the saved `target.id`. For a dry run, follow the [settings preview pattern](../../internal/providers/scim/settings_commands.go): embed the receipt with `dry_run: true`, add the resolved `proposed` definition and, for updates, `current`. Render the change for humans. Never invent a created ID.
- Queries identify the app, saved ID or draft, effective window, datasource UID, absolute range and view. Support `--share-link` and `--open` through the [Explore helpers](../../internal/datasources/query/sharelink.go). Include the underlying queries for the chosen view, not just the first query of a summary. These opt-in links can contain step values.

Use the [shared exit codes](../design/errors.md#map-the-outcome-to-an-exit-code): 0 for success including no traffic, 2 for invalid invocation, 3 for authentication or permission failures, 5 for cancellation or refusal, and 1 for other failures such as missing journeys, conflicts or incomplete queries. Distinguish an unavailable route from a missing ID and a failed datasource from no matches. Mark each new command [experimental](../design/command-naming.md#mark-experimental-commands-before-release) and Cloud-only, with cost and narrowing hints. Leave the stability of existing commands unchanged.

## Drawbacks

Query semantics can drift as the preview evolves. Summary calculations may require multiple scans, and a short output does not imply a cheap query. A fixed time range prevents the clock from moving between scans but does not freeze late-arriving telemetry. Definition edits are shared, and a dry run cannot reserve a name or lock a journey.

## Rationale and alternatives

Compound verbs under `gcx frontend apps` (`list-journeys <app>`, `get-journey <app> <id>`, `create-journey <app>`) keep journeys visually under their parent, but introduce two-positional-ID ambiguity and require a waiver for both parent-scoped `create` and `<app> <journey-id>`. Placing journeys in a sibling `gcx frontend journeys` group scoped by `--app` matches `gcx frontend sessions get <session-id> --app <app-id>` and keeps standard single-word CRUD verbs. A generic `gcx resources` manifest adapter was not chosen because journeys lack app-independent identity and portable reconciliation semantics.

A saved-only query forces users to write a shared definition to test it. A file-only authoring flow adds temp-file friction for quick 2-step funnels. Supporting `<journey-id>`, `-f FILE`, and repeatable `--step` flags on one `query` command keeps saved, file, and inline queries on identical flags and output shapes. Prefer a supported product aggregate API over generated SQL if it supplies the same results, bounds and access checks.

## Prior art

The [Faro provider design](2026-04-03-faro-provider-design.md) separates app resources from sibling operational groups. [Session retrieval](../../internal/providers/faro/session_commands.go) combines `--app` resolution with datasource queries (`gcx frontend sessions get <session-id> --app <app-id>`). CUJs reuse those boundaries, but return bounded aggregates rather than a session artifact.

## Unresolved questions

1. **Placement:** will gcx maintainers confirm the `--app`-scoped sibling group `gcx frontend journeys` (`list`, `get`, `create`, `update`, `query`), matching `gcx frontend sessions`? Record the decision in the approving PR and flip this RFC to `accepted` when the PR lands.
2. **Live definition writes:** on a disposable app with write approval, verify live Editor `create` → `get` → `update` → `get` for all five step types, name conflicts (`409`), stale `updatedAt` rejection and returned IDs. (Live reads and `--dry-run` are verified; write paths are verified against fake servers matching the backend handlers.)
3. **Overflow enforcement on managed Pinot clusters:** confirm with Frontend Observability whether managed Pinot brokers will honor `errorOnNumGroupsLimit = true` or expose a response notice when multistage group limits are exceeded.

## Future possibilities

Add filters, up to two grouping dimensions and comparison periods first. Session drill-downs, HTTP and error analysis, goal-first discovery and alternative paths can follow. A start-to-goal path that skips middle steps must remain distinct from completion of the defined journey.

## Terminology

A **journey** is an ordered definition for one app. An **entrant** is a session that matched its first step. A **funnel** counts how many entrants reached each successive step. The **completion window** is the maximum elapsed time for the ordered match, independent of the query's lookback period.
