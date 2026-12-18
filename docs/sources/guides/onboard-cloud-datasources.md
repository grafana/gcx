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

Run the command without `--dry-run`. At a terminal, gcx asks `Apply this plan? [y/N]`. To skip the question, pass `--force`, or set `GCX_AUTO_APPROVE=true`:

```shell
gcx datasources onboard gcp --force
```

In agent mode gcx never asks: without `--force` or `GCX_AUTO_APPROVE` it refuses and names `--force`. With closed input it reports that no confirmation is available. If you answer no, gcx changes nothing and exits with status 5 (cancelled).

### Large plans

A plan that creates more accounts and credentials than `--max-accounts` (default 10) needs a second confirmation by number. At a terminal, gcx asks you to type the number. In scripts and agent runs, pass the exact number with `--confirm-count`:

```shell
gcx datasources onboard gcp --force --confirm-count 42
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

If some accounts fail, the result lists each one and the exit status is 4 (partial failure), or 1 if every account failed. A failed preflight check exits with status 3 and prints what to ask an administrator for.

Both commands verify, as the new identity, that it can reach what the datasource needs, before creating the datasource. If a step fails, gcx rolls back what it created for that account and reports anything it could not undo. A project or subscription that already has the datasource is left alone.

### Azure role scope

By default, Azure roles are assigned on resource groups, not on the whole subscription. To assign the role on each whole subscription, pass `--subscription-scope`. The printed plan then warns that the role covers every resource in the subscription. Choose it only when resource-group access is not workable for you.

## Azure client secret expiry

{{< admonition type="warning" >}}
The client secret that `onboard azure` creates expires 180 days after creation. gcx does not rotate it, and nothing reminds you. When it expires, the datasource stops working until you replace the secret.
{{< /admonition >}}

- **What you see when it expires.** Queries and the datasource health check fail authentication. Azure reports an error such as `AADSTS7000222: The provided client secret keys for app '...' are expired`.
- **Find the expiry date.** gcx prints it when it creates the datasource (`client secret expires YYYY-MM-DD`) and includes it as `secretExpires` in the JSON result. Later, find the app's client ID in the datasource settings (`clientId`) and list its secrets with the Azure CLI:

  ```shell
  az ad app credential list --id <client-id> --query "[].endDateTime" -o tsv
  ```

- **Replace the secret.** Running `gcx datasources onboard azure` again does not rotate it: a subscription that already has an Azure Monitor datasource is left unchanged. Do one of the following:
  - Create a new secret with the Azure CLI (`az ad app credential reset --id <client-id> --append`), then paste it into the datasource's client secret field in Grafana. Remove the expired secret afterwards. Paste the secret's value, not its ID: using the ID fails with `AADSTS7000215` (invalid client secret).
  - Delete the datasource and the `gcx-grafana-...` app registration, then run `gcx datasources onboard azure` again to create new ones.

Plan a reminder before the date. Google Cloud service account keys created by `onboard gcp` do not expire by default, but they stay valid until you delete them.

## Cleanup

gcx does not rotate credentials. To remove an onboarded identity, delete the service account or app registration and its datasource.
