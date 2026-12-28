---
title: Migrate Knowledge Graph Cypher queries
labels:
  products:
    - cloud
description: Move Cypher queries from gcx kg entities query to gcx kg graph query.
keywords:
  - gcx
  - Grafana CLI
weight: 300
---

# Migrate Knowledge Graph Cypher queries

Use `gcx kg graph query` for new Cypher queries against Knowledge Graph. It returns exactly what your query's `RETURN` clause asks for, whether that's scalars, aggregates, nodes, relationships, or paths.

`gcx kg entities query` is deprecated, but it stays supported through v1.x with the same endpoint, flags, defaults, and `entities` and `edges` response. At `-v` or higher verbosity, it prints a deprecation warning to stderr. Stdout doesn't change, so existing JSON parsers keep working.

## Compare the commands

The two commands use different APIs and return different JSON, so they're not aliases. If a `graph query` request fails, gcx doesn't fall back to `entities query`.

| | Legacy command | New command |
|---|---|---|
| Invocation | `gcx kg entities query '<CYPHER>'` | `gcx kg graph query '<CYPHER>'` |
| API | `/v1/search/cypher` | `/v1/query/cypher` |
| JSON response | `entities`, `edges`, `pageNum`, `lastPage` | `columns`, `rows`, `stats` |
| Projection | Whole entities and edges | Values in the order of `columns` |
| Result bounds | `--page` | Literal Cypher `LIMIT`, with optional `ORDER BY` and `SKIP` |
| Health | `--insights-only` | Not returned. Use `kg entities list --insight any` or `kg entities inspect` with the `env`, `site`, and `namespace` the query returns |
| Default window | Last hour | Last hour |

`graph query` answers topology and projection questions. For basic entity lookup, keep using `kg entities list`. For root-cause analysis with health evidence, use `kg entities inspect`.

## Migrate a caller

To move a script or agent workflow to `graph query`, follow these steps:

1. Update the query:
   - Add a literal `LIMIT`.
   - Give every variable-length path an upper bound of at most 5 hops, such as `[:TYPE*1..5]`.

   The server accepts a subset of Cypher and limits query cost. If it rejects a query, the `CYPHER_*` error code tells you why.

1. Switch to `kg graph query` and update your output parser at the same time. Remove `--page` and `--insights-only`, which `graph query` doesn't have.

1. Run both commands with the same `--from` and `--to` window and compare the results before you switch over. The legacy command stays available while you migrate.

For example, a legacy caller gets whole entities and reads their names:

```bash
gcx kg entities query 'MATCH (s:Service) RETURN s LIMIT 10' --since 1h -o json \
  | jq '.entities[].name'
```

The new caller returns the names directly:

```bash
gcx kg graph query 'MATCH (s:Service) RETURN s.name AS name LIMIT 10' --since 1h -o json \
  | jq '.rows[][0]'
```

The response looks like this:

```json
{
  "columns": ["name"],
  "rows": [["checkout"], ["database"]],
  "stats": {"columnCount": 1, "rowCount": 2, "elapsedMs": 3}
}
```

## Read nodes and relationships

Return properties, like `s.name`, when that's all you need. It saves you from rebuilding entities to read one field.

When you return whole nodes and relationships, they have a different shape from legacy entities:

- **Nodes** have `labels` and `properties`. The legacy `type`, `name`, `scope`, and `insights` fields aren't part of a node.
- **Relationships** have `type`, `startRef`, `endRef`, and `properties`.

Node and relationship refs only mean something within one response. To match results across requests, use identity properties such as `name` and the scope properties. Read rows by position, not by column name, because column names can repeat.

## Limit results

Every query needs a literal `LIMIT`. Your stack caps it, at 300 rows by default, and rejects a larger `LIMIT` with an error that names the cap.

There's no `lastPage` or automatic pagination. `stats.rowCount` counts the rows returned, not all the matches, so a `rowCount` equal to your `LIMIT` can mean more rows exist. To get the next set of results, use literal `SKIP` and `LIMIT` with a deterministic `ORDER BY`. Separate requests aren't a consistent snapshot, so results can shift if the graph changes between them.

## Set the time window

`graph query` takes a positive `--since` duration, or both `--from` and `--to`. It rejects empty time flags, and `--from` must be before `--to`.

A node or relationship matches if it exists at any point in the window. The parts of a path don't need to exist at the same time.
