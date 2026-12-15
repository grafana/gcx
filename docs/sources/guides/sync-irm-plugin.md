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

{{< admonition type="caution" >}}
This command is experimental. It's a temporary workaround until IRM picks up new users and teams on its own. The command can change, or be removed when IRM no longer needs it.
{{< /admonition >}}

## Before you begin

[Configure a gcx context](../../configuration/) for a Grafana Cloud stack with Grafana IRM.
Your Grafana identity needs the `plugins.app:access` action scoped to `plugins:id:grafana-irm-app`. See [Roles and permissions for Grafana IRM](https://grafana.com/docs/grafana-cloud/observe-and-act/respond-to-incidents/set-up/manage-access/roles-and-permissions/#control-plugin-access).

## Request a refresh

After you create a Grafana user or team, and before you create an IRM object that refers to it, run:

```shell
gcx irm plugin sync
```

The output is similar to:

```console
✔ Requested a sync of the IRM plugin. The IRM copy can still be out of date.
```

A successful request can leave the IRM copy out of date. If the IRM create returns `Object does not exist`, wait before you retry the create.
