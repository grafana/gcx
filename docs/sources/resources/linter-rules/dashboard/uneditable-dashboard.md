---
title: uneditable-dashboard
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Dashboard lint rule uneditable-dashboard.
keywords:
  - gcx
  - Grafana CLI
weight: 100
---

# `uneditable-dashboard`

Checks that dashboard is not able to be edited in the ui. This is due to the fact dashboards are declared as code
and therefore that code should be the accurate source of truth for the dashboard
