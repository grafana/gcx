# HTML Pages

An HTML Page is `index.html` plus any `.js`, `.mjs`, `.css`, `.json`, `.csv`,
`.tsv`, `.md`, `.txt`, `.svg` and image (`.png`, `.jpg`, `.gif`, `.webp`,
`.avif`) files it loads, at most 64 files and 2 MiB each. The stack writes its
`page.json`; a push never sends it. There is no `package.json`, no TypeScript
and no build.

## How it runs

The page runs in the same isolated frame as every Grafana Page, with a script
in front of it that builds the document in browser load order: styles, then
markup, then scripts in document order, then `DOMContentLoaded` and `load`. It
reports the page started on the next task.

- Load the page's own files with relative paths: `<script src="app.js">`,
  `<link rel="stylesheet" href="styles.css">`, `<img src="logo.svg">`, CSS
  `url()` and `fetch('data.json')`. A `type="module"` script can't import the
  page's files; load them with their own `<script src>` first.
- `onclick`-style attributes in `index.html` work. In markup a script inserts
  later, attach listeners with `addEventListener`.
- The page has no network. A script or stylesheet from a CDN loads only when
  the page's network access allows its origin, so prefer inline code, SVG,
  canvas and `<grafana-panel>`.
- `<meta name="grafana-page-ready" content="manual">` holds the start until the
  page calls `grafana.ready()`; the stack still needs it within 15 seconds.

## Live data

Named queries go in `pages.bindings.json`, as in a React page (see
[data.md](data.md#bindings)):

```json
{"errors": {"title": "Checkout errors per second", "datasourceUid": "<uid>", "query": {"expr": "sum(rate(http_requests_total{service=\"checkout\",code=~\"5..\"}[5m]))"}}}
```

```html
<p id="rate" class="loading" data-page-sources='["errors"]'>Loading</p>
<grafana-panel binding="errors" type="timeseries" title="Errors" unit="reqps" height="280"></grafana-panel>
<script>
  grafana.subscribe('errors', (result) => {
    if (result.state === 'loading') return;
    const rate = document.getElementById('rate');
    rate.classList.remove('loading');
    rate.textContent = result.error ? `Could not load errors: ${result.error}` : `${grafana.lastValue(result).toFixed(2)} errors/s`;
  });
</script>
```

| API | What it does |
|-----|--------------|
| `grafana.subscribe(binding or query, listener, options?)` | Calls back with `{ state, frames, errors, error }`, again on each refresh, range or timezone change; returns a function that stops it. `state` is `'loading'` until data arrives. |
| `grafana.query(binding or query)` | A Promise of the first result |
| `grafana.rows(result)` | One object per row, keyed by field name, with the labels under `labels` |
| `grafana.series(result)` | `[{ name, labels, points: [{ time, value }] }]`, for line charts |
| `grafana.lastValue(result)` | The last number of the first numeric field |
| `<grafana-panel>` | A native panel: `binding`, `type` (timeseries, stat, gauge, table, barchart, piechart, heatmap…), `title`, `unit`, `decimals`, `height`, and `options` and `field-config` as JSON |
| `<grafana-time-picker>` | Quick ranges and refresh; `ranges="now-1h,now-24h"` picks the ranges |
| `grafana.setTimeRange({from, to})`, `grafana.refresh()` | Change the view from script |
| `grafana.context`, `grafana.onContext(listener)` | Range, timezone, colorMode, viewer, urlState |
| `grafana.urlState.get(key)`, `.set(key, value)` | View state in the page's link |
| `grafana.userStorage`, `grafana.navigate(path)`, `grafana.downloadCsv(...)`, `grafana.openAssistant({prompt})` | As in the React SDK |

## Styles

Plain elements look like Grafana in light and dark mode: headings, text,
links, tables, `<button>` (with `class="primary"`, `"secondary"` or
`"danger"`), inputs, `<select>`, `<code>`, `<pre>` and `<details>`. Helper
classes: `card`, `grid` (responsive columns), `row` (a wrapping flex row),
`muted`, `ok`, `warn`, `bad` and `loading`. For your own CSS, use the theme
variables: `--grafana-page-background`, `-surface`, `-surface-secondary`,
`-text`, `-text-secondary`, `-border`, `-border-strong`, `-primary`,
`-success`, `-warning`, `-error`, `-font-family`, `-font-monospace`,
`-radius`, `-spacing`, and `-series-1` to `-series-8` for data series. They
switch with the theme. `<meta name="grafana-page-styles" content="none">`
turns the element styles off.
