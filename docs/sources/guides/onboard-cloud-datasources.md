---
title: Create cloud datasources from a cloud sign-in
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Create least-privilege Google Cloud and Azure datasources from your gcloud or az sign-in with gcx.
weight: 9
---

# Create cloud datasources from a cloud sign-in

{{< admonition type="warning" >}}
These commands are experimental. They can change or be removed without following the normal versioning conventions.
{{< /admonition >}}

`gcx datasources onboard gcp` and `gcx datasources onboard azure` turn your cloud sign-in into healthy Grafana datasources. Each command discovers what you can see, prints a plan, checks that you hold the rights the plan needs, and changes nothing until you confirm.

## Before you begin

- A configured gcx context for the Grafana stack that gets the datasources. Refer to [Configuration](../../configuration/).
- For Google Cloud, the `gcloud` CLI signed in with `gcloud auth login`.
- For Azure, the Azure CLI signed in with `az login`.

## Review the plan first

Always start with a dry run. It prints the plan and runs the rights checks, then stops without creating anything:

```shell
gcx datasources onboard gcp --dry-run
gcx datasources onboard azure --dry-run
```

The plan and progress go to standard error. Standard output holds one result document, in JSON by default.

If a check fails, gcx prints the failed check, how to fix it, and the cloud CLI commands an administrator can run to set up the accounts and grants themselves. The checks run before anything is created.

## Apply the plan

Run the command without `--dry-run`. At a terminal, gcx asks `Apply this plan? (y/n)`. To skip the question, pass `--yes`:

```shell
gcx datasources onboard gcp --yes
```

Without a terminal, or in agent mode, gcx never asks. It prints the plan and stops unless you pass `--yes`.

### Large plans

A plan that creates more accounts and credentials than `--max-accounts` (default 10) needs a second confirmation by number. At a terminal, gcx asks you to type the number. In scripts and agent runs, pass the exact number with `--confirm-count`:

```shell
gcx datasources onboard gcp --yes --confirm-count 42
```

`--max-accounts` must be at least 1. Without a terminal it can lower the default but not raise it.

## What each command creates

| | Google Cloud | Azure |
| --- | --- | --- |
| Identity | One service account per project | One app registration per subscription |
| Role | Monitoring viewer, BigQuery data viewer and BigQuery job user, on the project | Monitoring Reader |
| Role scope | The project | Each resource group |
| Credential | A service account key, handed to Grafana and never printed | A client secret that expires after 180 days, handed to Grafana and never printed |
| Datasources | Cloud Monitoring and BigQuery per project | Azure Monitor per subscription |

Both commands verify, as the new identity, that it can reach what the datasource needs, before creating the datasource. If a step fails, gcx rolls back what it created for that account and reports anything it could not undo. A project or subscription that already has the datasource is left alone.

### Azure role scope

By default, Azure roles are assigned on resource groups, not on the whole subscription. To assign the role on each whole subscription, pass `--subscription-scope`. The printed plan then warns that the role covers every resource in the subscription. Choose it only when resource-group access is not workable for you.

## Rotation and cleanup

gcx does not rotate credentials. It reports the date an Azure client secret stops working. To remove an onboarded identity, delete the service account or app registration and its datasource.
