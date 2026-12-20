---
title: Create datasources for your cloud projects
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Discover your Google Cloud projects or Azure subscriptions and create Grafana datasources for them with gcx.
weight: 9
---

# Create datasources for your cloud projects

> **Experimental.** `gcx datasources onboard` may be removed, and its flags and responses may change without following semantic versioning.

`gcx datasources onboard` discovers the cloud resources your own sign-in can see, prints a plan, and, once you confirm, creates a least-privilege identity and Grafana datasources for them.

| Command | Discovers | Creates per resource | Datasources |
| --- | --- | --- | --- |
| `gcx datasources onboard gcp` | Google Cloud projects | One service account and key | Cloud Monitoring and BigQuery |
| `gcx datasources onboard azure` | Azure subscriptions and resource groups | One app registration and client secret | Azure Monitor |

## Before you start

- Sign in to the cloud CLI first: `gcloud auth login` for Google Cloud, `az login` for Azure. gcx acts as you until the new identity exists.
- Configure a Grafana context that may create datasources.
- Hold enough cloud rights to create identities and grant roles. If a right is missing, gcx stops before changing anything and prints the commands an administrator must run.

## Review the plan

Run a dry run first. It prints the plan and checks your rights, then stops:

```shell
gcx datasources onboard gcp --dry-run
gcx datasources onboard azure --dry-run
```

For Google Cloud, the plan names the project billed for Cloud Monitoring API calls on each datasource. For Azure, the plan lists the role scope and warns when it is wide.

The plan and progress go to standard error. Standard output holds one result document, in JSON unless you pass `-o`.

## Apply the plan

Without `--dry-run`, gcx asks for confirmation before the first change. Pass `--force` to skip the prompt:

```shell
gcx datasources onboard gcp --force
```

In agent mode, or without a terminal, gcx prints the plan and refuses to apply unless `--force` or `GCX_AUTO_APPROVE` is set.

Apply steps are safe to repeat. If a step fails, run the command again to repair what is missing. Datasources are health-checked after creation, and the result lists any that failed.

### Large plans

A plan that creates more accounts and credentials than `--max-accounts` (default 10) needs a second confirmation by number. At a terminal, gcx asks you to type the number. In scripts and agent runs, pass the exact number with `--confirm-count`:

```shell
gcx datasources onboard gcp --force --confirm-count 42
```

`--max-accounts` must be at least 1. Without a terminal it can lower the default but not raise it.

## Azure options

By default the Monitoring Reader role is assigned on each resource group. `--subscription-scope` assigns it on each whole subscription instead, which gives wider access. The client secret expires after 180 days; see [Azure client secret expiry](#azure-client-secret-expiry).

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

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Everything was created |
| 3 | A right is missing; nothing was changed |
| 4 | Some resources failed and others succeeded |
| 1 | Every resource failed |
| 5 | The plan was not confirmed, including a large plan without its count |

Credentials are never printed. They are handed to Grafana as the datasource credential.

## Cleanup

gcx does not rotate credentials. To remove an onboarded identity, delete the service account or app registration and its datasource.
