---
aliases:
  - ./guides/available-resources/ # /docs/grafana/<GRAFANA_VERSION>/ai-tools/grafana-cli/gcx/guides/available-resources/
title: Work with your resources
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Grafana and Grafana Cloud resources you can manage with gcx, and the commands to use for each.
keywords:
  - gcx
  - Grafana CLI
  - resources
weight: 7
---

# Work with your resources

`gcx` lets you manage resources across Grafana and Grafana Cloud, from dashboards and alert rules to SLOs, on-call schedules, and synthetic checks. To learn what a resource is, refer to [What is a resource in Grafana](https://grafana.com/docs/grafana/latest/as-code/resources/#what-is-a-resource-in-grafana).

With `gcx` you can work with resources in two ways:

- [Declarative resource workflows](#declarative-resource-workflows): Manage resources as JSON or YAML files with a single set of commands.
- [Product-specific commands](#product-specific-commands): Use dedicated commands for each Grafana area or Grafana Cloud product.

You can also [query your telemetry](#query-telemetry), such as metrics, logs, traces, and profiles, from the command line.

{{< admonition type="note" >}}
For the Grafana roles, RBAC actions, and Grafana Cloud access policy scopes each area requires, refer to [Roles and permissions](../permissions/).
{{< /admonition >}}

## Declarative resource workflows

Use [`gcx resources`](../cli-reference/#gcx-resources) to pull, push, inspect, edit, validate, and delete resources as JSON or YAML manifests. The same commands work for Grafana-native resources, such as `dashboards`, `folders`, `alertrules`, `routingtrees`, `templategroups`, and `timeintervals`, and for supported Grafana Cloud provider resources.

To find out which resource types your instance serves, run [`gcx resources list-types`](../cli-reference/#gcx-resources-list-types). To view example manifests, run [`gcx resources list-examples`](../cli-reference/#gcx-resources-list-examples).

For step-by-step workflows, refer to [Resource management workflows](./manage-resources/).

## Product-specific commands

Each Grafana area and Grafana Cloud product also has its own commands to create, inspect, update, and operate its resources. Areas that also list `gcx resources` in the table support both ways of working.

The following table lists the main Grafana areas and Grafana Cloud products you can manage with `gcx`. For the complete list of commands, refer to the [CLI reference](../cli-reference/) or run the command with `--help`.

| Area | What you can manage | Command | Guides |
| --- | --- | --- | --- |
| **Adaptive Telemetry** | Rules, policies, and recommendations for Adaptive Metrics, Logs, Traces, and Profiles, the Adaptive Metrics analyzed metrics catalog, and log archiving (experimental) | [`gcx metrics adaptive`](../cli-reference/#gcx-metrics-adaptive), [`gcx logs adaptive`](../cli-reference/#gcx-logs-adaptive), [`gcx logs archive`](../cli-reference/#gcx-logs-archive), [`gcx traces adaptive`](../cli-reference/#gcx-traces-adaptive), [`gcx profiles adaptive`](../cli-reference/#gcx-profiles-adaptive) | <ul><li>[Use gcx to manage Adaptive Metrics resources](https://grafana.com/docs/grafana-cloud/observe-and-act/adaptive-telemetry/adaptive-metrics/manage-as-code/use-gcx-to-manage-adaptive-metrics-resources/)</li><li>[Adaptive Metrics rules behavior](./adaptive-metrics-rules/)</li></ul> |
| **Agent Observability** | AI agents, conversations, evaluations, human review queues, model cards, and prompt templates | [`gcx agento11y`](../cli-reference/#gcx-agento11y) | |
| **Alerting** | Alert rules, contact points, notification policies, related alerting configuration, imported Alertmanager configurations (experimental), and alert rule quality findings (experimental) | [`gcx alert`](../cli-reference/#gcx-alert), [`gcx resources`](../cli-reference/#gcx-resources) | <ul><li>[Lint resources](./lint-resources/)</li><li>[Use gcx to manage alerting resources](https://grafana.com/docs/grafana/latest/alerting/set-up/provision-alerting-resources/gcx-provisioning/)</li></ul> |
| **Annotations** | Annotations on dashboards and panels, organization-wide annotations, and annotation tags | [`gcx annotations`](../cli-reference/#gcx-annotations) | |
| **Application Observability** | Monitored services and their settings | [`gcx appo11y`](../cli-reference/#gcx-appo11y) | |
| **Dashboards** | Dashboards, their version history, and rendered snapshots | [`gcx dashboards`](../cli-reference/#gcx-dashboards), [`gcx resources`](../cli-reference/#gcx-resources) | <ul><li>[Dashboards as code](./dashboards-as-code/)</li><li>[Install a dashboard from grafana.com or a file](./manage-resources/#install-a-dashboard-from-grafanacom-or-a-file)</li><li>[Lint resources](./lint-resources/)</li><li>[Linter rules](./linter-rules/)</li></ul> |
| **Data sources** | Data source configurations and health checks | [`gcx datasources`](../cli-reference/#gcx-datasources) | |
| **Database Observability** | Monitored database instances | [`gcx dbo11y`](../cli-reference/#gcx-dbo11y) | |
| **Error Tracking** | Projects, errors and their events, comments, assignees, releases, environments, transactions, custom fields, users, heatmaps, and source maps (experimental) | [`gcx error-tracking`](../cli-reference/#gcx-error-tracking) | |
| **Fleet Management** | Collectors and configuration pipelines | [`gcx fleet`](../cli-reference/#gcx-fleet) | |
| **Folders** | Folders | [`gcx resources`](../cli-reference/#gcx-resources) | |
| **Frontend Observability** | Frontend apps, source maps, user sessions, and session recordings | [`gcx frontend`](../cli-reference/#gcx-frontend) | |
| **Grafana Assistant** | Conversations, investigations, MCP servers, Watchers (experimental), change review checks (experimental), and your linked GitHub account (experimental) | [`gcx assistant`](../cli-reference/#gcx-assistant) | <ul><li>[Manage Watchers](./manage-assistant-watchers/)</li><li>[Manage Assistant change review checks](./manage-change-review-checks/)</li><li>[Manage Assistant MCP servers](./manage-assistant-mcp-servers/)</li><li>[Link your GitHub account](../guides/link-github-account/)</li><li>[Check Assistant usage and limits](../guides/assistant-usage/)</li></ul> |
| **Grafana Cloud platform** | Organization memberships and Grafana Cloud stacks | [`gcx cloud`](../cli-reference/#gcx-cloud) | |
| **Grafana Pages** | Live pages on Grafana data: drafts and published pages (experimental) | [`gcx pages`](../cli-reference/#gcx-pages) | [Build Grafana Pages](./build-grafana-pages/) |
| **Instrumentation** | Kubernetes clusters, cluster apps, and monitored services | [`gcx instrumentation`](../cli-reference/#gcx-instrumentation) | |
| **IRM Incidents** | Incidents and post-incident reviews | [`gcx irm incidents`](../cli-reference/#gcx-irm-incidents), [`gcx resources`](../cli-reference/#gcx-resources) | [Incident descriptions](./manage-resources/#incident-descriptions) |
| **IRM OnCall** | Schedules, escalation chains, integrations, team working hours, and other OnCall configuration | [`gcx irm oncall`](../cli-reference/#gcx-irm-oncall) | [Manage OnCall notification rules](./manage-oncall-notification-rules/), [Change OnCall order](./manage-oncall-ordering/) |
| **Knowledge Graph** | Entities, relationships, relationship derivations, and the rules that shape them | [`gcx kg`](../cli-reference/#gcx-kg) | <ul><li>[Manage relationship derivations](./manage-kg-derivations/)</li><li>[Migrate Knowledge Graph Cypher queries](./migrate-kg-cypher-queries/)</li></ul> |
| **Machine Learning** | Forecasts, holidays, outlier detectors, and their alerts | [`gcx ml`](../cli-reference/#gcx-ml), [`gcx resources`](../cli-reference/#gcx-resources) | <ul><li>[Use gcx to manage Machine Learning resources](https://grafana.com/docs/grafana-cloud/ai-tools/machine-learning/additional-configuration/gcx/)</li><li>[Manage Machine Learning resources as code](./manage-machine-learning/)</li></ul> |
| **Organization** | User memberships, service accounts, service account tokens, and direct fixed RBAC role assignments in the selected Grafana organization | `gcx org` | <ul><li>[Manage organization users](./organization-users/)</li><li>[Manage organization service accounts and RBAC roles](./org-service-accounts/)</li></ul> |
| **Performance Testing (k6)** | Projects, project limits, load tests, schedules, test runs and their results, label keys, environment variables, and private load zones. Test run traces and artifacts are experimental | [`gcx k6`](../cli-reference/#gcx-k6) | |
| **SCIM provisioning** | SCIM sync settings, the SCIM endpoint, and SCIM-provisioned users | [`gcx scim`](../cli-reference/#gcx-scim) | [Manage SCIM provisioning](./manage-scim/) |
| **SLOs** | SLO definitions and reports | [`gcx slo`](../cli-reference/#gcx-slo), [`gcx resources`](../cli-reference/#gcx-resources) | [Use gcx to manage SLO resources](https://grafana.com/docs/grafana-cloud/observe-and-act/alert-and-measure-reliability/slo/set-up/gcx/) |
| **Synthetic Monitoring** | Checks, probes, and saved queries | [`gcx synthetic-monitoring`](../cli-reference/#gcx-synthetic-monitoring), [`gcx resources`](../cli-reference/#gcx-resources) | |

The experimental `gcx alert quality list` command requires Grafana Enterprise or Grafana Cloud with support for alert quality filters and pagination and the `alerting.ruleQuality` feature toggle enabled. The endpoint isn't available in Grafana OSS.

The command returns the first 50 matching rules by default. Use `--limit` to change the page size or `--all` to fetch every match. In JSON and YAML, `items` contains the rules and `metadata.counts.total` is the count after filtering, across all pages. `metadata.context` contains the unfiltered `nonCompliant` and `total` counts and, when available, the `complianceScore`. Check `metadata.truncated` before treating the results as complete, even with `--all`.

## Query telemetry

Use the signal commands to query your data sources directly from the command line:

| Signal | Command | Guides |
| --- | --- | --- |
| **Metrics** | [`gcx metrics`](../cli-reference/#gcx-metrics) | |
| **Logs** | [`gcx logs`](../cli-reference/#gcx-logs) | [Find logs for a trace, log patterns, and dropped logs](../guides/find-logs/) |
| **Traces** | [`gcx traces`](../cli-reference/#gcx-traces) | |
| **Profiles** | [`gcx profiles`](../cli-reference/#gcx-profiles) | [Compare profiles](../guides/compare-profiles/) |

To continue in Grafana, add `--share-link` or `--open` to a query command to print or open the query in Explore. On the `query` commands and `gcx profiles diff`, add `--drilldown-link` or `--open-drilldown` to use the matching Drilldown app instead; the `metrics` commands have no Drilldown equivalent. If Drilldown can't show the query, `gcx` uses the Explore link.

To investigate an empty dashboard or missing application telemetry, refer to [Diagnose missing telemetry](../guides/diagnose-missing-telemetry/).
