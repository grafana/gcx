---
aliases:
  - ../guides/lint-resources/ # /docs/grafana/<GRAFANA_VERSION>/ai-tools/grafana-cli/gcx/guides/lint-resources/
title: Lint resources
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Use gcx to lint resources.
keywords:
  - gcx
  - Grafana CLI
  - observability as code
  - telemetry
weight: 2
---

# Lint resources with `gcx`

Use the Grafana CLI linter to verify that resources, such as dashboards and alert rules, comply with good practices and environment-specific policies.

## Use the linter

To lint resources run:

```shell
gcx dev lint run ./resources
```

The following applies:

- Directories are recursively explored.  
- All [built-in rules](../linter-rules/) are enabled by default.

### Configure linter rules

For a finer control, you can configure the linter rules:

```shell
# Disable all rules for a resource type:
gcx dev lint run --disable-resource dashboard ./resources

# Disable all rules in a category:
gcx dev lint run --disable-category idiomatic ./resources

# Disable specific rules:
gcx dev lint run --disable uneditable-dashboard --disable panel-title-description ./resources

# Enable rules for specific resource types:
gcx dev lint run --disable-all --enable-resource dashboard ./resources

# Enable only some categories:
gcx dev lint run --disable-all --enable-category idiomatic ./resources

# Enable only specific rules:
gcx dev lint run --disable-all --enable uneditable-dashboard ./resources
```

## Define custom linting rules

Custom and built-in rules are defined in [Rego](https://www.openpolicyagent.org/docs/policy-language), the policy language used by [Open Policy Agent (OPA)](https://www.openpolicyagent.org/). This ensures that resources comply with policies specific to your environment.

You can scaffold new custom rules with `gcx`:

```shell
# Creates a new "dashboard" linter rule in the current directory:
gcx dev lint new dashboard custom-rule
```

This generates a file with the bootstrapped rule:

```rego
# METADATA
# description: Briefly describe the rule here.
# custom:
#  severity: warning
package custom.gcx.rules.dashboard.idiomatic["custom-rule"]

import data.gcx.result
import data.gcx.utils

# Dashboard v1
report contains violation if {
	utils.resource_is_dashboard_v1(input)

	input.spec.timezone != "utc"

	violation := result.fail(rego.metadata.chain(), sprintf("timezone is '%s', expected 'utc'", input.spec.timezone))
}

# Dashboard v2
report contains violation if {
	utils.resource_is_dashboard_v2(input)

	input.spec.timeSettings.timezone != "utc"

	violation := result.fail(rego.metadata.chain(), sprintf("timezone is '%s', expected 'utc'", input.spec.timeSettings.timezone))
}
```

To set the rule's severity, update its `custom.severity` annotation. Valid values are `warning` and `error`.

Refer to the existing [Built-in rules](https://github.com/grafana/gcx/tree/main/internal/linter/bundle/gcx/rules) for inspiration to write custom ones.

### Rules for other resources

You can create rules for other resource types than dashboards, or in categories other than `idiomatic`:

```shell
# Creates a new "alertrule" linter rule, categorized under "bug":
gcx dev lint new alertrule custom-rule -c bug
```

### Run custom rules

To run your custom rules with the built-in rules, pass their path with `--rules`:

```shell
gcx dev lint run --rules ./custom-rules ./resources
```

Custom rules run in a restricted OPA sandbox. The following built-in OPA functions aren't available in custom rules, and no flag turns them back on:

| Disallowed function | Reason |
| ------------------ | ------ |
| `http.send` | Network exfiltration vector |
| `net.*` (all `net.` prefixed functions) | Network exfiltration vector |
| `opa.runtime` | Runtime introspection and environment disclosure |

Built-in rules aren't affected.