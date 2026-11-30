---
title: Link your GitHub account to Grafana Assistant
menuTitle: Link your GitHub account
description: Use gcx to link the GitHub account Grafana Assistant uses to author pull requests and answer @grafana mentions with your GitHub permissions.
labels:
  products:
    - cloud
  stage: experimental
keywords:
  - gcx
  - assistant
  - github
weight: 110
---

# Link your GitHub account to Grafana Assistant

Grafana Assistant authors pull requests and answers `@grafana` mentions with the permissions of the GitHub account linked to your Grafana user. Use `gcx` to link that account, check which one is linked, and unlink it. **GitHub account commands are experimental and require Grafana Cloud**.

## Before you begin

- [Configure a gcx context](../../configuration/) for a Grafana Cloud stack with GitHub connected to Grafana Assistant, and sign in to it with `gcx login --oauth`. A GitHub account links to a Grafana user, so a context that uses a service account token can't run these commands.
- Linking requires the `grafana-assistant-app.chats:access` or `grafana-assistant-app.github:write` action.

## Link your account

```shell
gcx assistant github-account link
```

`gcx` opens GitHub in your browser. Approve access there while your browser is signed in to Grafana as the same user as your `gcx` context. `gcx` links whichever GitHub account approves, so your GitHub and Grafana usernames don't need to match. The command waits up to 10 minutes and finishes when the link completes. You can then close the browser tab.

When an account is already linked, `link` changes nothing. To link a different account, unlink the current one first.

## Check the linked account

```shell
gcx assistant github-account status
```

An account shows as not linked when its GitHub authorization has been revoked. Run `link` again to restore it.

## Unlink your account

```shell
gcx assistant github-account unlink
```

Unlinking also revokes Grafana Assistant's GitHub authorization for the account. The command asks for confirmation; use `--force` to skip it. An account connected under **Git hosts** in Grafana Assistant settings can only be disconnected there.
