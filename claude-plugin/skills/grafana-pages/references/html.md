# HTML Pages

An HTML Page is `index.html` plus any `.js`, `.mjs`, `.css`, `.json`, `.csv`,
`.tsv`, `.md`, `.txt`, `.svg` and image (`.png`, `.jpg`, `.gif`, `.webp`,
`.avif`) files it loads, at most 64 files and 2 MiB each; gcx pushes images of
at most 1400 KiB, as for React pages. The stack writes its `page.json`; a push
never sends it. There is no `package.json`, no TypeScript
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
- The page can't read `pages.bindings.json` or `pages.design.json`: a `fetch`
  of either fails on a stack. Name a binding in `subscribe`, and keep a title
  the page shows for it in your script.
- `onclick`-style attributes in `index.html` work. In markup a script inserts
  later, attach listeners with `addEventListener`.
- The page scrolls inside its frame, which fills the view, so
  `position: sticky` and viewport units behave as in a browser tab. The base
  styles already pad the page by 16 to 32 px; don't add page padding of your
  own. To cap a wide page's width, set `max-width` and `margin-inline: auto`
  on your own wrapper.
- The page has no network. A script or stylesheet from a CDN loads only when
  the page's network access allows its origin, so don't load a chart library:
  use `<grafana-chart>`, or inline SVG and canvas.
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
<grafana-chart binding="errors" title="Errors" unit="reqps"></grafana-chart>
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
| `grafana.subscribe(binding or query, listener, options?)` | Calls back with `{ state, frames, errors, error }`, again on each refresh, range or timezone change; returns a function that stops it. `state` is `'loading'` until data arrives. The first call comes before `subscribe` returns, so subscribe once at startup, not from code the listener runs. Subscribe at startup only to the bindings the opening view shows, and to a selected item's bindings when it is selected: a snapshot waits for every subscribed query and gives up after about 25 seconds. |
| `grafana.query(binding or query)` | A Promise of the first result |
| `grafana.rows(result)` | One object per row, keyed by field name, with the labels under `labels` |
| `grafana.series(result)` | `[{ name, labels, points: [{ time, value }] }]`, for line charts. For one value per label, such as requests per service from an instant query, take each series' `labels` and its last point's `value`. A series without the label is named after the whole query: read `labels`, and name such a series yourself, such as `(no label)` |
| `grafana.lastValue(result)` | The last number of the first numeric field |
| `<grafana-chart>` | A chart the page draws itself, which shows in screenshots, PDFs and public links. The data picks it: values over time are a time series, one value per series ranked bars, a single value a stat, other rows a table; `type` (`timeseries`, `bars`, `stat`, `table`) overrides it. `binding`, `title`, `unit` (Grafana unit ids, or any word), `decimals`, `min`, `max`, `height`, `thresholds="80,90"`, `reducer` (`last`, `mean`, `max`, `min`, `sum`), `limit`, `legend="false"`, `zoom="false"`; `chart.data` or a `data='[...]'` attribute takes rows such as `[{"service":"api","errors":12}]`, series or a result. A drag over a time series sets the page's range. |
| `grafana.format(value, unit, decimals?)` | A number as the charts show it, such as `3.34 MiB`, or `1.98M` for `short`. Units are Grafana's ids, such as `short`, `percent`, `percentunit`, `bytes`, `ms`, `s`, `reqps` and `currencyUSD`; any other word is a suffix. A count from `increase()` comes back as a fraction, such as 77.4 requests: round it first |
| `<grafana-panel>` | A native panel in its own frame, for what `<grafana-chart>` doesn't draw (heatmap, geomap, logs, traces…): `binding`, `type`, `title`, `unit`, `decimals`, `height`, and `options` and `field-config` as JSON |
| `<grafana-time-picker>` | Quick ranges and refresh; `ranges="now-1h,now-24h"` picks the ranges |
| `grafana.setTimeRange({from, to})`, `grafana.refresh()` | Change the view from script |
| `grafana.context`, `grafana.onContext(listener)` | `{ range: { from, to }, timezone, colorMode: 'light' or 'dark', locale, refresh, viewer: { login, name }, urlState }`; `from` and `to` are strings, relative (`now-24h`) or ISO times |
| `grafana.urlState.get(key)`, `.set(key, value)`, `.all()` | View state in the page's link, as strings; `.set(key)` with no value removes the key |
| `grafana.userStorage`, `grafana.navigate(path)`, `grafana.downloadCsv(...)`, `grafana.openAssistant({prompt})` | As in the React SDK |

## Styles

An HTML Page starts in the `grafana-native` style pack: Grafana's colours,
Inter and JetBrains Mono, and an element kit of `.gn-*` classes. For a look of
its own, declare another pack in `pages.design.json`, such as
`{"style": "keynote"}` or `{"style": "keynote", "palette": "paper"}`, or
create the page with `--style <id>`, which writes it. The stack applies the
pack's fonts, palettes and kit when it saves the page, and refuses a pack it
doesn't have with the ones it has. Take colours and fonts from the pack's
tokens: `--style-bg`, `--style-surface`, `--style-ink`, `--style-muted`,
`--style-line`, `--style-accent`, `--style-on-accent`, `--style-series-1` to
`-6`, `--style-good`, `--style-warn`, `--style-bad`, `--style-font-display`,
`--style-font-body` and `--style-font-mono`. `{"style": "none"}` keeps the
host theme alone, with the variables below.

Build with the kit's classes before writing your own CSS for the same thing:
`gn-title`, `gn-meta`, `gn-standfirst`, `gn-heading`, `gn-panel`, `gn-stats`
and `gn-stat`, `gn-table`, `gn-status`, `gn-tile`, `gn-chip`, `gn-note`,
`gn-segmented`, `gn-btn`, `gn-finding`, `gn-kv`, `gn-meter`, `gn-caption` and
`gn-method`; [design.md](design.md#use-the-style-packs-kit) says what each is
for, gives the markup of the ones with parts, and says how the page should
look.

Plain elements already look finished in light and dark mode: headings, text,
links, tables, `<button>` (with `class="primary"`, `"secondary"`, `"ghost"` or
`"danger"`), inputs, `<select>`, `<code>`, `<pre>` and `<details>`. Helper
classes: `card` (a raised fill, flat inside another card), `grid` (responsive
columns), `stack`, `row` (a wrapping flex row), `lead`, `muted`, `badge`,
`callout`, `kpi`, `ok`, `warn`, `bad` and `loading`. For your own CSS, use the
pack's tokens above; with `{"style": "none"}`, the theme variables
`--grafana-page-background`, `-surface`, `-surface-secondary`, `-text`,
`-text-secondary`, `-border`, `-border-strong`, `-primary`, `-success`,
`-warning`, `-error`, `-font-family`, `-font-monospace`, `-radius`,
`-spacing`, and `-series-1` to `-series-8` for data series. They switch with
the theme. `<meta name="grafana-page-styles" content="none">` turns the
element styles off.
