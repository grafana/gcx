---
title: panel-title-description
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Checks that every dashboard panel has a title and a description.
keywords:
  - gcx
  - Grafana CLI
weight: 100
---

# `panel-title-description`

Checks that every panel has a title and description.

## Best practice

Every panel should have a title that clearly describes the panel's purpose.

Every panel should also have a more detailed description, which appears in the panel's tooltip.

## Possible exceptions

If a panel's title and visualization are descriptive enough, you can leave out the description and turn off the rule when you run the linter. This also turns off the title check:

```shell
gcx dev lint run --disable panel-title-description ./resources
```

For more options, refer to [Configure linter rules](../../../lint-resources/#configure-linter-rules).