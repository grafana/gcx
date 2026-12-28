---
title: Query SQL data sources from a file
labels:
  products:
    - cloud
    - enterprise
    - oss
description: Execute SQL queries from a file or standard input with gcx.
weight: 7
---

# Query SQL data sources from a file

Instead of passing SQL on the command line, you can read it from a file or from standard input. The MySQL, PostgreSQL, ClickHouse, Athena, Microsoft SQL Server, BigQuery, and Pinot query commands accept a file with `-f` or `--filename`:

```shell
gcx datasources mysql query -d UID --filename ./query.sql -o json
gcx datasources mssql query -d UID -f ./query.sql -o json
```

To read from standard input, pass `-`. If you type the query in a terminal, press Ctrl+D on macOS or Linux to end the input:

```shell
cat query.sql | gcx datasources postgres query -d UID -f - -o json
```

Use only one input source: a positional SQL expression, `--expr`, or `--filename`. If the file is missing, unreadable, or empty, `gcx` fails before it loads your configuration or sends a request to the data source.

## Row limits

`gcx` runs SQL from a file exactly as written, including comments and line endings, and doesn't apply its default row limit. It prints a warning on `stderr` to remind you. Put any `LIMIT` or `TOP` clause you need in the SQL itself.

You can't combine `--filename` with `--limit`, not even `--limit 0`. SQL that you pass on the command line keeps the default row limit. The data source or server can still apply its own limits.
