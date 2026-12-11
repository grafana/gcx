---
title: uneditable-dashboard
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Checks that a dashboard can't be edited in the Grafana UI, so code stays the source of truth.
keywords:
  - gcx
  - Grafana CLI
weight: 100
---

# `uneditable-dashboard`

Checks that a dashboard can't be edited in the Grafana UI. When you manage dashboards as code, the code is the source of truth, so changes made in the UI drift from it.

The rule reports a warning when the dashboard's `spec.editable` field isn't `false`, including when the field is missing. To fix it, set `editable` to `false` in the dashboard spec:

```json
{
  "spec": {
    "editable": false
  }
}
```
