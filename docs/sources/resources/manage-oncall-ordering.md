---
title: Change OnCall order
labels:
  products:
    - cloud
description: Move OnCall escalation steps and integration routes to a zero-based position with gcx.
keywords:
  - gcx
  - OnCall
  - escalation
  - routes
weight: 7
---

# Change OnCall order

Use `update-position` to move an escalation step within its chain or a route within its integration. Position `0` is first. The backend renumbers the other entries in that chain or integration.

Use a context with access to IRM OnCall. For authentication and permissions, refer to [Roles and permissions](../../permissions/).

## Move an escalation step

List the steps to find the step ID, then set its position:

```bash
gcx irm oncall escalation-policies list
gcx irm oncall escalation-policies update-position <step-id> --position 0
```

Escalation steps run in chain order. Moving a step changes when it runs.

## Move an integration route

List routes to find the route ID, then set its position:

```bash
gcx irm oncall routes list
gcx irm oncall routes update-position <route-id> --position 1 -o json
```

Routes match from top to bottom. The first matching route handles the alert. Position `1` is the second route.

## Understand the result and limits

Each update sends the move request immediately. `--position` is required. Negative positions and blank IDs are usage errors. The backend applies the requested index or returns an error.

These commands cannot read back the current position. The structured result's `position` is the requested index. The result omits `changed` because the command cannot detect a no-op.

Resource manifests do not carry a position field. Use the dedicated commands to change order; a resource pull or push does not manage it.
