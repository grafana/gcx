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

## Azure options

By default the Monitoring Reader role is assigned on each resource group. `--subscription-scope` assigns it on each whole subscription instead, which gives wider access. The client secret expires after 180 days, and the result reports the date.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Everything was created |
| 3 | A right is missing; nothing was changed |
| 4 | Some resources failed and others succeeded |
| 1 | Every resource failed |
| 5 | The plan was not confirmed |

Credentials are never printed. They are handed to Grafana as the datasource credential.
