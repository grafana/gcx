---
title: JSON output
description: Understand the JSON shapes gcx commands emit with --json field selection, and how to pipe them to jq and scripts.
labels:
  products:
    - cloud
    - enterprise
    - oss
keywords:
  - gcx
  - JSON
  - jq
  - output
weight: 50
---

# Understand JSON output

Many `gcx` commands accept a `--json` flag to select which fields to print,
for example:

```sh
gcx irm incidents list --json spec.title,spec.status
```

## Output shapes

Field selection doesn't change the shape of the result: `--json` keeps
whatever shape the command already emits, and different commands emit
different shapes.

- **Bare arrays**: many list commands return a JSON array of objects.
  `gcx irm incidents list` is one of them:

  ```json
  [{"spec.title": "My incident", "spec.status": "active"}]
  ```

- **`items` envelopes**: some list commands wrap their results in an
  object with an `items` key, typically alongside pagination fields:

  ```json
    {"items": [{"spec.title": "My incident", "spec.status": "active"}]}
  ```

  Typed envelopes can use a different key instead of `items`.

- **Single objects** stay flat, with no envelope:

  ```json
  {"spec.title": "My incident", "spec.status": "active"}
  ```

## Check the shape before you script

Because the shape depends on the command, check it before writing a
pipeline. `jq type` tells you whether you got an array or an object:

```sh
gcx irm incidents list --json spec.title,spec.status | jq type
# "array"
```

You can also discover the field paths a command offers with `--json list`:

```sh
gcx irm incidents list --json list
```

## Pipe to `jq`

Match the filter to the shape the command returns:

```sh
# Bare array: iterate the array itself.
gcx irm incidents list --json spec.title,spec.status | jq '.[] | .["spec.title"]'
```

For a command that returns an `items` envelope, select the envelope
first:

```sh
jq '.items[]'
```

If you expected a bare array and got an object, check for an `items`
key (or the envelope key the command documents) before assuming an
error.
