---
title: Diagnose missing telemetry
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Use gcx to diagnose missing telemetry.
keywords:
  - gcx
  - Grafana CLI
  - observability as code
  - telemetry
weight: 7
---

# Diagnose missing telemetry with `gcx`

If you're investigating an empty dashboard or missing application telemetry, use this guide to learn how to use `gcx` to gather evidence before proposing a repair. You don't need a new diagnostic skill or Grafana Cloud.

You can investigate directly or use an agent with `gcx` existing skills. Start with evidence, ask before repairs, and verify the original symptom afterward. If you use an agent, its harness and model access are separate from `gcx`.

## Before you begin

Before you begin, make sure to:

- Follow [Install gcx](../../installation) if `gcx version` is unavailable.
- Follow [Install `gcx` skills for agents](../../use-gcx-with-agents/#install-gcx-agent-skills) for your harness. Start a session that can discover the installed skills. The existing `debug-with-grafana` skill handles investigation; `setup-gcx` helps with setup.
- Use a reachable Grafana instance supported by your `gcx` version, with access to the relevant datasources. A static instrumentation check alone does not provide a telemetry destination.
- If you have no backend, [start docker-otel-lgtm](https://github.com/grafana/docker-otel-lgtm#run-the-docker-image)   for a local development sink. Setting up a sink does not authorize changing an existing application's exporter. A local proof does not establish that your production destination works.
- Know which application or fixture you may inspect. Do not enumerate unrelated containers, environments, or services to compensate for missing context.

The command examples use the current `gcx` command surface. Check `gcx version` and the relevant command's `--help` when following them with another release.

## Connect without changing your usual context

If you have already configured the destination, use explicit `--config` and `--context` arguments. Don't switch the current context just for this investigation. Otherwise, create a separate private configuration outside your checkout. 

The examples use `GCX_CONFIG`, the actual `gcx` environment override. If it's pointing at another configuration, unset it first:

```bash
GCX_DIAGNOSTICS_DIR=$(mktemp -d)
export GCX_CONFIG="$GCX_DIAGNOSTICS_DIR/config.yaml"
(umask 077; printf '{}\n' > "$GCX_CONFIG")
```

Keep the path until cleanup. In another terminal, set the variable to the same path; don't create a second empty configuration by repeating the block.

### Log in 

For an existing Grafana destination, use interactive login with a new context in that file, replacing the example URL:

```bash
gcx login diagnostics --config "$GCX_CONFIG" \
  --server https://your-grafana.example
```

For local LGTM, use that repository's local connection instructions instead of this login step. Refer to [Configure gcx](../../configuration) for supported authentication methods. **Supply credentials locally through the supported authentication flow**, not in chat, copied transcripts, or committed files. Prefer read-only access when available as approval instructions don't restrict API permissions.

### Check the overrides

Environment overrides can still affect the selected configuration. Review which overrides you intentionally set before running queries and don't dump your whole environment or configuration into a transcript. Don't disable TLS verification to make a connection error disappear.

Use your selected context name below, where `diagnostics` is the login example:

```bash
gcx config check --config "$GCX_CONFIG" --context diagnostics
gcx datasources list --config "$GCX_CONFIG" --context diagnostics
```

### Verify the connection and authentication

Stop and resolve any connection or authentication errors before interpreting query results. 

For example, against a Prometheus datasource:

```bash
gcx metrics query 'vector(1)' --datasource 'PROMETHEUS_DATASOURCE_UID' \
  --error-on-empty \
  --config "$GCX_CONFIG" --context diagnostics
```

Keep in mind the following:

- Choose the datasource UID returned by discovery, rather than assuming a default.
- A successful configuration check doesn't prove application ingestion.  
- A returned value proves that query path works, not that the application emitted metrics. 

With `--error-on-empty`, an empty response exits unsuccessfully; without it, a successful empty query, an invalid query, and a failed connection are different observations. The flag is supported on the Prometheus query, Loki logs/metrics, Tempo search/metrics, and Pyroscope query commands, but it's not a generic flag for unrelated datasource query commands.

### Check range-query resolution

For Prometheus range queries, set `--step` when investigating short-lived changes:

```bash
gcx metrics query 'vector(1)' --datasource 'PROMETHEUS_DATASOURCE_UID' \
  --since 1h --step 1s -o json \
  --config "$GCX_CONFIG" --context diagnostics
```

gcx derives the point budget from the range and step so Grafana's default budget doesn't reduce the requested resolution. The minimum step is `1ms`; budgets above `100000` intervals are rejected. Increase `--step` or shorten the range if the budget exceeds this limit. Omitting `--step` preserves the default interval behavior.

JSON output includes the requested and observed timestamp spacing in `resolution`. gcx warns when they differ. Datasource limits or gaps in data can increase the observed spacing, so a coarser result alone doesn't prove that samples are missing from storage.

## Use an agent for diagnostics

Start the agent in the relevant application or test checkout, and provide it with the symptoms and boundaries for diagnostics:

- The original dashboard URL, failed test assertion, or checker finding.
- The explicit gcx config path, context, and intended destination (no secrets).
- The application/service identity and one representative operation, if known.
- The UTC time window, observed query, and request/trace identifiers, if available.
- The relevant Compose project, deployment, or Collector configuration you own.
- Which resources may be inspected and which actions require approval.

Make sure the agent doesn't invent answers and to identify what information or access is missing. For example, use this prompt, filling in what you know:

```
Use the existing gcx skills to investigate `<symptom>`. Query only `<config path and context>` and inspect only `<application/fixture scope>`. The expected operation is `<operation>` in `<time window>`. Diagnose first and distinguish observed evidence from hypotheses. State what you could not observe; do not infer data loss from missing access. Ask before changing application, Collector, dashboard, or test configuration, restarting resources, or enabling payload logging. Do not weaken an assertion to make a test pass. Propose the smallest justified repair, and stop for approval.
```

An empty dashboard can result from no data being created, export failure, filtering, an incorrect query, or a time/identity mismatch. Static configuration and absence of results are leads, not proof of a particular failure boundary.

**Always ask for the evidence supporting each conclusion and the next discriminating check**.

## Verify a repair and restore the environment

After approving a specific change:

1. Exercise a fresh representative operation and record its time and available identifiers. Old telemetry must not satisfy the recovery check.
2. Query the relevant datasource, then recheck the original dashboard or rerun the original test uncached. A successful backend query alone does not prove the panel or assertion is correct.
3. Review the actual diff and runtime changes. Functional recovery doesn't prove that unrelated dashboard or configuration fields were preserved.
4. Restore temporary diagnostic configuration and logging. Remove temporary backups and stop only resources created for this investigation, after confirming they are no longer needed. Never clean up pre-existing resources by assumption.
5. Record the confirmed cause, remaining unknowns, approved changes, and result.

Debug-exporter payloads and logs may contain sensitive data. Enable them only with permission, for a bounded investigation, and never publish raw output. Avoid full environment dumps or HTTP payload logging that can expose credentials.

If you created the private directory above, inspect it locally and remove only that directory when finished. Remove any diagnostic credentials stored by login using your normal credential-management process; deleting a config file doesn't revoke a server-side token. Explicit configuration or context arguments leave your usual current context unchanged. Don't delete an existing configuration used for the investigation, or revoke a credential shared with another workflow.
