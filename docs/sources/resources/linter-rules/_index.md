---
title: Linter rules
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Built-in gcx lint rules and the restrictions on custom rules.
keywords:
  - gcx
  - Grafana CLI
weight: 100
---

# Linter rules

Run `gcx dev lint list-rules` to list the rules bundled with your installed version.

- [Panel title and description](./dashboard/panel-title-description/)
- [Panel units](./dashboard/panel-units/)
- [Valid PromQL targets](./dashboard/target-valid-promql/)
- [Uneditable dashboards](./dashboard/uneditable-dashboard/)

## Custom rules

Custom rules are loaded via `gcx dev lint run --rules <path>`. They run inside a
restricted OPA capabilities sandbox. The following built-in
OPA functions are **not available** in custom rules:

| Disallowed builtin | Reason |
| ------------------ | ------ |
| `http.send` | Network exfiltration vector |
| `net.*` (all `net.` prefixed builtins) | Network exfiltration vector |
| `opa.runtime` | Runtime introspection / environment disclosure |

No flag is provided to re-enable these functions. Bundled rules are unaffected.
