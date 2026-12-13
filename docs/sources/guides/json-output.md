# JSON output

Many `gcx` commands accept a `--json` flag to select which fields to print,
for example:

```sh
gcx irm incidents list --json spec.title,spec.status
```

## Output shapes

Field selection keeps the shape of the collection it selects from:

- **Resource lists** are wrapped in an `items` envelope:
  ```json
  {"items": [{"spec.title": "My incident", "spec.status": "active"}]}
  ```
- **Bare arrays** stay bare arrays.
- **Single objects** stay flat (no envelope).

## Piping to `jq` and scripts

Because lists come back wrapped, select the envelope first:

```sh
gcx irm incidents list --json spec.title,spec.status | jq '.items[] | .["spec.title"]'
```

If you expected a bare array and got an object with an `items` key,
that is the documented shape — not an error.
