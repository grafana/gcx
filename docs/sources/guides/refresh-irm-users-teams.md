---
title: Refresh IRM users and teams
description: Request a background refresh of the IRM copy of Grafana users and teams.
labels:
  products:
    - cloud
keywords:
  - gcx
  - IRM
  - synchronization
weight: 140
---

# Refresh IRM users and teams

Grafana IRM keeps its own copy of your Grafana users and teams, and refreshes it on a schedule. Until the next refresh, creating an IRM object that refers to a new user or team fails with `Object does not exist`.

Use `gcx irm plugin sync` to request a background refresh.

{{< admonition type="note" >}}
This command is experimental. It's a temporary workaround until IRM picks up new users and teams on its own. The command might change, or be removed once IRM no longer needs it.
{{< /admonition >}}

## Before you begin

- [Configure a gcx context](../../configuration/) for a Grafana Cloud stack with Grafana IRM.
- Make sure your identity has the `plugins.app:access` action scoped to `plugins:id:grafana-irm-app`. Refer to [Roles and permissions for Grafana IRM](https://grafana.com/docs/grafana-cloud/observe-and-act/respond-to-incidents/set-up/manage-access/roles-and-permissions/#control-plugin-access).

## Request a refresh

Run this after you create a Grafana user or team, and before you create an IRM object that refers to it:

```shell
gcx irm plugin sync
```

The output is similar to the following:

```console
✔ Requested a sync of the IRM plugin. The IRM copy can still be out of date.
```

The refresh runs in the background. If creating the object still fails with `Object does not exist`, wait and try again.
