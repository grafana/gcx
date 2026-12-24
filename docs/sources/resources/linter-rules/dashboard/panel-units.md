---
title: panel-units
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Checks that the unit set on each dashboard panel is a valid Grafana unit.
keywords:
  - gcx
  - Grafana CLI
weight: 100
---

# `panel-units`

Checks that the unit set on each panel is in the [list of units](https://github.com/grafana/grafana/blob/main/packages/grafana-data/src/valueFormats/categories.ts) defined in Grafana. Grafana's custom unit forms (`prefix:`, `suffix:`, `time:`, `si:`, `count:`, `currency:` and `bool:` followed by text, for example `count:req` or `bool:yes/no`) are accepted too. Panels without a unit pass.

## Best practice

Every panel should have an appropriate unit.

## Possible exceptions

The rule reports any unit that isn't in the list, including on panels that use value mappings or show non-numeric values.

A panel might show something that has no predefined unit, or whose unit is clear from the visualization title. In this case, you can turn off the rule when you run the linter:

```shell
gcx dev lint run --disable panel-units ./resources
```

For more options, refer to [Configure linter rules](../../../lint-resources/#configure-linter-rules).