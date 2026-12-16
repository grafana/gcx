---
aliases:
  - ../guides/org-service-accounts/ # /docs/grafana/<GRAFANA_VERSION>/ai-tools/grafana-cli/gcx/guides/org-service-accounts/
title: Manage organization service accounts and RBAC roles
menuTitle: Manage service accounts and RBAC
description: Manage service accounts, tokens, and direct RBAC role assignments in the selected Grafana organization.
labels:
  products:
    - cloud
    - enterprise
    - oss
keywords:
  - gcx
  - Grafana
  - organization
weight: 220
---

# Manage organization service accounts and RBAC roles

Use `gcx org service-accounts` and `gcx org roles` to manage service accounts, save service account tokens to private files, and assign fixed role-based access control (RBAC) roles in your selected Grafana organization.

## Before you begin

Before you begin, ensure you have the following:

- A configured and authenticated `gcx` context for your Grafana instance. Refer to [Configure gcx](../../configuration/) and [Authenticate gcx](../../authentication/).
- Grafana permissions for each service account or role operation. These commands use your context's Grafana credentials, not a Grafana Cloud access policy token.
- Grafana Cloud or Grafana Enterprise to list or assign RBAC roles (`gcx org roles list` and `gcx org service-accounts add-role`).

## Create and list service accounts

To create a service account without a basic organization role and list service accounts in the selected organization, run:

```sh
gcx org service-accounts create <NAME> --role None
gcx org service-accounts list --limit 50
```

Replace _`<NAME>`_ with a name for the service account, such as `automation`.

`--role` sets the basic organization role and defaults to `None`. Valid case-sensitive values are `None`, `Viewer`, `Editor`, and `Admin`. Use `None` when you want to grant narrower access with a fixed RBAC role instead.

`list` fetches all pages from Grafana before applying `--limit` (default `50`). Pass `--limit 0` to return every service account.

JSON and YAML output of `service-accounts list` and `roles list` is a `gcx.list` envelope: the rows are under `items`, and `metadata` reports whether `--limit` cut the list. `metadata.counts.total` is the number of rows that match, so for `roles list` it respects `--filter`.

## Assign a fixed RBAC role

To find a fixed RBAC role and assign it to a service account, run:

```sh
gcx org roles list --filter fixed:org.users:writer
gcx org service-accounts add-role <SERVICE_ACCOUNT_ID> <ROLE_UID>
```

Replace _`<SERVICE_ACCOUNT_ID>`_ with the positive integer ID of the service account, and _`<ROLE_UID>`_ with the exact `uid` from `gcx org roles list`.

Role lookup and assignment follow these rules:

- **Client-side filtering**: `--filter` matches a case-sensitive substring of the role `name` locally after `gcx` fetches all roles. Omit `--filter` to list roles without filtering, and pass `--limit 0` to return all matches.
- **Fixed roles only**: The resolved role's `name` must start with `fixed:`. Custom roles are rejected.
- **Additive assignment**: `add-role` verifies that the target is a service account and adds an organization-scoped assignment (`global: false`). Existing RBAC role assignments and the basic organization role stay unchanged.

## Create a service account token

To create a token and write its key to a new private file, run:

```sh
gcx org service-accounts create-token <SERVICE_ACCOUNT_ID> <TOKEN_NAME> --ttl 24h --output-file ./token.txt
```

Replace _`<SERVICE_ACCOUNT_ID>`_ with the positive integer ID of the service account, and _`<TOKEN_NAME>`_ with a name for the token, such as `automation`.

Token creation enforces the following behavior:

- **Token lifetime**: `--ttl` defaults to `1h` and accepts a non-negative duration in whole seconds. Pass `0` for a token that doesn't expire.
- **Private output file**: `--output-file` is required and rejects existing files or symbolic links. `gcx` creates the file with mode `0600` outside Windows, and with a protected ACL on Windows that grants access only to the current user, `SYSTEM`, and `Administrators`.
- **No secret on stdout**: The file contains the token key and a trailing newline. `stdout` prints an artifact receipt, never the token key.
- **Automatic cleanup on write failure**: `gcx` reserves the file before calling the API. If writing the file fails after Grafana creates the token, `gcx` removes the file and attempts to revoke the token. If revocation also fails, the error reports the token ID and service account ID for manual cleanup. If any error occurs after `gcx` sends the token request, check the account's tokens before you retry.

{{< admonition type="caution" >}}
Don't pass `--insecure-log-http-payload` when creating a token. Its HTTP response dump can expose the token key.
{{< /admonition >}}

## Revoke a token or delete a service account

To revoke a token or delete a service account and all of its tokens, run:

```sh
gcx org service-accounts delete-token <SERVICE_ACCOUNT_ID> <TOKEN_ID> --force
gcx org service-accounts delete <SERVICE_ACCOUNT_ID> --force
```

Replace _`<SERVICE_ACCOUNT_ID>`_ and _`<TOKEN_ID>`_ with their positive integer IDs.

Both commands prompt for confirmation unless you pass `--force` or set `GCX_AUTO_APPROVE=true` (required in agent mode). Declining the prompt exits with code `5`.

## Preview changes and handle write errors

Every mutation command supports `--dry-run`:

- `create`, `delete`, `create-token`, and `delete-token` validate inputs locally without checking server permissions, sending write requests, or creating files.
- `add-role --dry-run` reads the role list and the service account to verify both exist, without sending a write request.

Write requests (`POST`, `PATCH`, and `DELETE`) use a single attempt and aren't retried automatically. If a connection fails, Grafana might already have applied the write, so check the state in Grafana before running the command again.

## Next steps

- [Manage organization users](../organization-users/)
- [Roles and permissions](../../permissions/)
