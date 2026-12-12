---
title: Inspect SQL table constraints
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Inspect declared MySQL and PostgreSQL keys and relationships with gcx.
weight: 8
---

# Inspect SQL table constraints

Use the `describe-constraints` command to list the declared primary key, unique, check, and foreign key constraints of a MySQL or PostgreSQL table. For PostgreSQL, it also shows exclusion (`EXCLUDE`) constraints:

```shell
gcx datasources mysql describe-constraints mydb.orders -d UID
gcx datasources postgres describe-constraints public.orders -d UID -o json
```

You must name the database (MySQL) or schema (PostgreSQL), either in the table argument, such as `mydb.orders`, or with `--database` or `--schema`:

```shell
gcx datasources mysql describe-constraints orders --database mydb -d UID -o yaml
gcx datasources postgres describe-constraints orders --schema public -d UID -o wide
```

The database user that the data source connects as needs permission to read the table's catalog metadata.

## Output

Every output format contains the same metadata:

- Table and wide output show one row per constraint, with its columns and referenced columns in declared order, and its foreign key actions.
- JSON, YAML, and agent mode output contain a `table` object, with the table's namespace and name, and a `constraints` array.

If the table exists but has no declared constraints, `constraints` is an empty array (`[]`). If the table doesn't exist, the command returns an error.

## Limitations

- The command returns only constraints declared in the database. It doesn't infer relationships from matching column names or sample values.
- MySQL doesn't expose the columns of `CHECK` constraints, so their `columns` array is empty.
- The command supports only MySQL and PostgreSQL.

To inspect a table's columns, use the `describe-table` command.
