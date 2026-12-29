---
aliases:
  - ../guides/organization-users/ # /docs/grafana/<GRAFANA_VERSION>/ai-tools/grafana-cli/gcx/guides/organization-users/
title: Manage organization users
description: Read and remove user memberships in the selected Grafana organization.
labels:
  products:
    - cloud
    - enterprise
    - oss
keywords:
  - gcx
  - Grafana
  - organization
weight: 210
---

# Manage organization users

Use `gcx org users` to list, inspect, and remove user memberships in the Grafana organization for your selected context.

`gcx org` manages the organization inside a Grafana instance or stack. To list organizations in your Grafana Cloud account instead, run `gcx cloud orgs list`.

## Before you begin

Before you begin, ensure you have the following:

- A configured and authenticated `gcx` context for your Grafana instance. Refer to [Configure gcx](../../configuration/) and [Authenticate gcx](../../authentication/).
- Grafana permissions for the user operations you want to run. `gcx org users` uses your context's Grafana credentials, not a Grafana Cloud access policy token. Grafana checks your permissions on each request.

Commands use your current context by default. Pass `--context` to target another context.

## List organization users

To list up to 50 users in the selected organization, run:

```sh
gcx org users list
```

To include user display names (`NAME`) in the table or return every user as JSON, run:

```sh
gcx org users list -o wide
gcx org users list --limit 0 -o json
```

`gcx` fetches the full organization user list and applies `--limit` to the output. Pass `--limit 0` to return all users.

Structured output (`-o json`, `-o yaml`, or agent mode) returns a `gcx.list` envelope: `type`, `schema_version`, `metadata` and an `items` array. Each user includes `orgId`, `userId`, `login`, `email`, `role`, and other membership fields. `metadata` is always present. When `--limit` truncates the list, `metadata.truncated` is `true`, `metadata.counts.total` is the number of users in the organization, and `metadata.next` is the command that returns every user.

## Get a user

To inspect one user in the selected organization, pass an exact, case-sensitive login, email address, or numeric user ID:

```sh
gcx org users get <USER>
```

Replace _`<USER>`_ with the user's login, email address (for example, `alice@example.com`), or numeric user ID.

`get` reads the selected organization's user list and returns a single user object. It doesn't search other organizations or the global Grafana user directory. If _`<USER>`_ matches no user or more than one user, the command fails. Use the numeric user ID when a login or email address is ambiguous.

## Remove users from the organization

Removing a user only removes their membership from the selected organization. Their Grafana account and memberships in other organizations stay intact.

Preview the removal first with `--dry-run`, then remove the membership:

```sh
gcx org users remove <USER> --dry-run
gcx org users remove <USER> --force
```

Replace _`<USER>`_ with one or more exact, case-sensitive logins, email addresses, or numeric user IDs.

`remove` handles target resolution, confirmation, and batch results as follows:

- **Target resolution**: `gcx` resolves every argument against the selected organization's full user list before sending any write request, the same way as `get`. If an identifier is missing or ambiguous, nothing is removed. Multiple arguments that resolve to the same user remove that user once.
- **Dry run**: `--dry-run` lists the resolved `targets` (including user and organization IDs) without sending write requests, so you can check who loses access before you remove anyone.
- **Confirmation**: Without `--dry-run`, `gcx` prompts for confirmation. Pass `--force` or set `GCX_AUTO_APPROVE=true` to skip the prompt (required in agent mode). Declining the prompt exits with code `5`.
- **Batch output and errors**: Output defaults to YAML (or JSON in agent mode, or with `-o json`) and reports `succeeded`, `failed`, and `skipped` counts. Applied batches attempt every resolved user and list details only for failures, not for successful removals. If any removal fails, `gcx` reports each failed user ID and error in input order and exits with code `4`.
- **No write retries**: Delete requests aren't retried automatically. If a connection fails after you send a write, check the organization's user list before running the command again.

## Next steps

- [Manage organization service accounts and RBAC roles](../org-service-accounts/)
- [Roles and permissions](../../permissions/)
