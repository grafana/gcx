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

`gcx irm plugin sync` requests a refresh of the IRM copy of Grafana users and teams.
Run it after you create a Grafana user or team, before you create an IRM object
that refers to that user or team.

```shell
gcx irm plugin sync
```

The refresh runs in the background. A successful response means that IRM accepted
the request. It does not confirm that the copy is current. A later write can still
need a retry.

This command is experimental. It is a temporary bridge until IRM makes new users
and teams available without a caller-triggered refresh. The command can change or
be removed when that backend constraint is removed.
