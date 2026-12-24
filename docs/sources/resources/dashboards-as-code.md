---
aliases:
  - ../guides/dashboards-as-code/ # /docs/grafana/<GRAFANA_VERSION>/ai-tools/grafana-cli/gcx/guides/dashboards-as-code/
title: Manage dashboards as code with gcx
menuTitle: Manage dashboards as code
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Use gcx to manage dashboards as code.
keywords:
  - gcx
  - Grafana CLI
  - observability as code
weight: 4
---

# Manage dashboards as code with `gcx` 

With this workflow, you can define and manage dashboards as code, saving them to a version control system like Git. This is useful for teams that want to maintain a history of changes, collaborate on dashboard design, and ensure consistency across environments.

## Before you begin

In order to use the `gcx dev serve` functionality, you need to enable a feature toggle in your configuration file:

```ini
[feature_toggles]
kubernetesDashboards = true
```

Refer to [Configure Grafana](https://grafana.com/docs/grafana/latest/setup-grafana/configure-grafana/#feature_toggles) to learn more about enabling feature toggles.

Although the local preview proxy supports service account token, Basic, and mTLS contexts, use a service account token instead of OAuth for `gcx dev serve`. OAuth is rejected before startup until refresh-token rotation can be persisted safely by the long-running server.

`gcx dev serve` listens on `127.0.0.1` by default. Its checks against requests from other websites are only complete on a loopback address, so it prints a warning if you pass `--address` with any other address. Only bind to another address if you need remote access.

## Workflow

To manage dashboards as code with `gcx` follow these steps:

1. Use a dashboard generation script (for example, with the [Foundation SDK](https://github.com/grafana/grafana-foundation-sdk)). You can find an example implementation in the Grafana as code [hands-on lab repository](https://github.com/grafana/dashboards-as-code-workshop/tree/main/part-one-golang-starter).
1. Serve and preview the output of the dashboard generator locally:
   ```shell
   gcx config use-context YOUR_CONTEXT  # for example "dev"
   gcx dev serve --script 'go run scripts/generate-dashboard.go' --watch './scripts'
   ```
1. When the output looks correct, generate dashboard manifest files:
   ```shell
   go run scripts/generate-dashboard.go --generate-resource-manifests --output './resources'
   ```
1. Push the generated resources to your Grafana instance:
   ```shell
   gcx config use-context YOUR_CONTEXT  # for example "dev"
   gcx resources push -p ./resources/
   ```

## Choose the dashboard API version

Write new dashboard manifests as `dashboard.grafana.app/v2`. Tabs and rows layouts (`TabsLayout`, `RowsLayout`) need v2. `gcx dev generate` and `gcx dev scaffold` use v2. `gcx dev import` keeps the version your Grafana instance returns, which is v2 on current Grafana.

`gcx dashboards create` and `gcx dashboards update` send a manifest to the API version in its `apiVersion` field if your Grafana instance serves it. Otherwise, they send it to the server's preferred version and print a warning. To choose the version yourself, add `--api-version`.

## Create a dashboard as a draft

On Grafana Cloud and Grafana Enterprise, you can create a dashboard as a draft. A draft stays out of dashboard lists until you publish it.

To create a draft:

1. Check that draft mode is on for your organization:

   ```shell
   gcx resources get lifecyclesettings.dashboardlifecycle.grafana.app/default --jq .spec.draftMode
   ```

   If it doesn't print `true`, you can't create drafts. Create the dashboard without `--draft`.

1. Create the dashboard with `--draft`:

   ```shell
   gcx dashboards create -f dashboard.yaml --draft
   ```

   The dashboard gets the `grafana.app/lifecycle=draft` label. If draft mode is off or `gcx` can't read it, the command fails and creates nothing.

1. To list drafts along with your other dashboards, run:

   ```shell
   gcx dashboards list --include-drafts
   ```

To publish a draft, fetch it with `gcx dashboards get <NAME> -o yaml`, delete the `grafana.app/lifecycle` label, and apply it with `gcx dashboards update <NAME> -f <FILE>`.

`gcx resources push` doesn't add the draft label.