# Designing a Page

A Page should read like current product UI, not an older dashboard: an answer
up front, confident type, generous space and quiet surfaces. These rules apply
to React and HTML Pages alike; a React project's
`.agents/skills/page-design/SKILL.md` says the same at more length.

## Open with the answer

- Let the reader's task decide what the page shows and the style pack decide
  how it looks. Above the main view keep to a specific title, one line of
  scope (subject, time range, source) and at most one sentence of about 25
  words with the main finding. Put method, definitions and caveats beside the
  evidence or below it.
- Write specific headings and plain copy in sentence case. Cut repeated
  summaries, promotional language and closing recaps.

## Show the evidence

- Show evidence, not labels for it. Each item a view repeats, such as a
  service, team or component, carries its name, what the reader compares
  across items (one measure, two at most) drawn as a sparkline, bar or
  figure, and a flag only where something is wrong. The rest of what a
  request lists for an item, such as owners, links and descriptions, goes in
  the item's detail view.
- Drop text that repeats on every item, zeros included: "0 incidents" on
  twenty rows hides the two that have one. Say the common case once for the
  group ("in production unless a row says otherwise") and label only the
  exceptions.
- Compare like items in rows, not cards. More than about eight items of one
  kind that carry numbers, such as services, components or teams, go in one
  table, even when the request calls the page a map, an overview or a
  catalogue: the name with a one-line description under it, a state column
  that stays empty unless something differs, and each measure as two cells,
  a bar or sparkline and its figure, so both line up down the page. Head
  each group with a row that carries the group's totals. Let the reader
  reorder the rows by each measure and filter them to what needs attention,
  and show the selected row's detail beside the table.
- Keep tiles for a handful of things to pick from, or for items that are
  each a small chart. A grid of same-sized cards makes the reader hunt for
  the busiest item; rows answer it in one glance down a column. Layers,
  stages and teams are groups of rows, not columns or bands of cards.
- Open with a sentence that states the finding over unboxed figures, and put
  what needs attention beside the main view, where a selection's detail can
  replace it. Let that side column grow with the page: one that scrolls on
  its own is cut off in screenshots and PDFs.
- Give a headline figure something to read it against: its trend, its parts
  as a segmented bar, or the items behind it.
- Show every option of a short choice as tabs or a segmented control, not a
  select, and hold a loading value's place at its size instead of writing
  "Loading…".

## Type and space make the hierarchy

- Set a clear scale: a large, semibold, tightly tracked title (about 28–34 px);
  section headings about 18–20 px; body 14–15 px; labels, notes and captions
  12–13 px in the muted colour, never uppercase. Headline figures are large
  and tabular, with units smaller and muted.
- Separate sections with space (32–48 px) and a heading, not with boxes or
  rules around them.

## One level of surfaces

- A raised surface (a panel or card) holds one view. Nothing inside it gets a
  border or a box of its own: separate items with space, faint rules between
  rows, or tinted tiles and chips.
- Prefer a fill to an outline wherever you need a surface, and give an item
  one treatment: a fill or a rule, never a border and a tint together.
- Show state with a status dot or pill and its label; never colour, thicken
  or dash an outline to show it. Leave selection to the kit, which draws it
  for `aria-pressed="true"` on a `gn-tile`, `gn-pick` or `gn-chip` button and
  `aria-selected="true"` on a table row or tab.
- Before you add a border, check whether space or a heading already does its
  job. A page with more than a handful of bordered boxes, or any box inside a
  box, needs another pass.

## Colour, charts and controls

- Colour belongs to data and to the one thing that needs action; everything
  else is ink and muted text. Take every colour and font from the style pack's
  `--style-*` tokens, so viewers can recolour the page.
- Keep charts light: faint gridlines, no frame, direct labels where they fit,
  units and time scope stated.
- Use the pack's controls (segmented control, buttons, chips) and give custom
  ones labels, keyboard operation and visible focus.

## Use the style pack's kit

A pack's element kit gives recurring elements one finished treatment; use its
classes before writing your own CSS for the same thing. An HTML Page starts in
Grafana native, whose kit includes:

| Class | For |
|-------|-----|
| `gn-title`, `gn-meta`, `gn-standfirst` | Headline, scope line, the one-sentence finding |
| `gn-heading`, `gn-heading-sub` | Section heading outside panels, with its subline |
| `gn-subheading` | Heading for a group inside a panel or rail, such as "Owners" |
| `gn-panel`, `gn-panel-head`, `gn-panel-title`, `gn-panel-note` | A raised surface for one view; flat when nested |
| `gn-stats`, `gn-stat`, `gn-stat-label`, `gn-stat-value`, `gn-stat-delta`, `gn-delta` | Headline figures and their changes |
| `gn-table`, `gn-table-group`, `gn-num`, `gn-cell-sub` | Tables with selectable rows and a heading row per group; the cell classes work only inside one |
| `gn-status` (`-good`, `-warn`, `-bad`, `-accent`, `-pill`), `gn-status-dot` | Labelled status; no tone is neutral, `-accent` suits "in progress" |
| `gn-tile`, `gn-tile-title`, `gn-tile-note`, `gn-tile-foot` | Tinted tiles for a handful of items in a grid, selectable as buttons |
| `gn-chip`, `gn-note` (`-warn`, `-bad`) | Compact pills; a tinted note beside the evidence |
| `gn-spark`, `gn-spark-area` | A sparkline in a table cell, figure or tile |
| `gn-tabs`, `gn-segmented`, `gn-btn`, `gn-pick`, `gn-link` | Controls; `gn-tabs` holds `role="tab"` buttons |
| `gn-finding`, `gn-finding-title`, `gn-finding-body` | A finding between faint rules: lead sentence, muted evidence |
| `gn-kv`, `gn-meter` (`-track`, `-fill`, `-wide`), `gn-stackbar`, `gn-caption`, `gn-method` | Key–value lists, inline bars, part-to-whole bars, captions, method notes |
| `gn-skeleton` | Stands in for a value that is still loading |

Rows that compare like items are one table. A `gn-table-group` row heads
each group, with the group's name in a `th` and its totals in cells under
their columns. A row with `tabindex="0"` is selectable; set
`aria-selected="true"` on the selected one and handle click, Enter and
Space. Each measure takes two cells, the graphic and its figure, under one
heading that spans both:

```html
<table class="gn-table">
  <thead>
    <tr>
      <th>Component</th>
      <th>State</th>
      <th colspan="2" class="gn-num">Requests, last 24 hours</th>
      <th colspan="2" class="gn-num">Commits, 13 weeks</th>
    </tr>
  </thead>
  <tbody>
    <tr class="gn-table-group">
      <th colspan="2" scope="rowgroup">Products <small>What people use</small></th>
      <td colspan="2" class="gn-num">79% of requests · <b>1.55M</b></td>
      <td colspan="2" class="gn-num">5,792</td>
    </tr>
    <tr tabindex="0" aria-selected="false">
      <td>Checkout <span class="gn-cell-sub">Cart, payment and order confirmation</span></td>
      <td><span class="gn-status gn-status-bad"><span class="gn-status-dot"></span>Open incident</span></td>
      <td>
        <span class="gn-meter gn-meter-wide" role="img" aria-label="42% of the busiest component">
          <span class="gn-meter-track"><span class="gn-meter-fill" style="width: 42%"></span></span>
        </span>
      </td>
      <td class="gn-num"><b>646K</b></td>
      <td><svg class="gn-spark" viewBox="0 0 100 28" preserveAspectRatio="none" role="img" aria-label="Commits per week, 13 weeks">…</svg></td>
      <td class="gn-num"><b>1,856</b></td>
    </tr>
    <tr tabindex="0" aria-selected="false">
      <td>Search <span class="gn-cell-sub">Catalogue search and filters</span></td>
      <td></td>
      <td>…the bar, as above…</td>
      <td class="gn-num"><b>212K</b></td>
      <td>…the sparkline, as above…</td>
      <td class="gn-num"><b>417</b></td>
    </tr>
  </tbody>
</table>
```

The second row is the common case: its state cell is empty, because the
heading above the table already says "in production unless a row says
otherwise".

- Use one `tbody` per group. When the reader orders the rows by a measure,
  drop the group rows and show one ranked list, with each row's group as a
  muted word after its name.
- Leave a state cell empty for the common case, and a measure's two cells
  empty when the item has no value, with `gn-num` still on the second. Where
  the measure does not apply, write a short muted note such as "Code in
  another repo" in one cell across both (`colspan="2"`).
- Set the column widths yourself with `table-layout: fixed` and a `colgroup`:
  about 40% for the name, the rest shared by the state and the measures.
- On a phone the kit stacks this table by itself: each row becomes its name,
  with any state beside it, over its measures, and the headings become their
  key. Give the table no scroll container and no minimum width.
- Put the order and the filter above the table, as a `gn-segmented` control
  and `gn-chip` buttons with `aria-pressed`, and keep both and the selected
  row in `grafana.urlState`.

A sparkline is an `svg` that stretches to its box, with the line as a path
and an optional area under it; `--gn-spark-color` recolours it:

```html
<svg class="gn-spark" viewBox="0 0 100 28" preserveAspectRatio="none" role="img" aria-label="Commits per week, 13 weeks">
  <path class="gn-spark-area" d="M0 20 L50 8 L100 14 L100 28 L0 28 Z" />
  <path d="M0 20 L50 8 L100 14" />
</svg>
```

A tile, for a handful of things to pick from, carries its name, a flag only
when one applies, and its evidence in the foot, which sits at the bottom so
a row of tiles lines up. As a button it is selectable:

```html
<button class="gn-tile" type="button" aria-pressed="false">
  <span class="gn-tile-title">Checkout</span>
  <span class="gn-status gn-status-bad"><span class="gn-status-dot"></span>Open incident</span>
  <span class="gn-tile-foot">
    <svg class="gn-spark" viewBox="0 0 100 28" preserveAspectRatio="none" role="img" aria-label="Commits per week, 13 weeks">…</svg>
    <span><b>1,856</b> commits</span>
  </span>
</button>
```

The pieces with parts of their own:

```html
<span class="gn-status gn-status-warn"><span class="gn-status-dot"></span>Partial</span>

<span class="gn-meter"><span class="gn-meter-track"><span class="gn-meter-fill" style="width: 62%"></span></span>62%</span>

<div class="gn-stackbar" role="img" aria-label="5 partial, 1 in progress, 1 missing">
  <span style="flex: 5; background: var(--style-warn)"></span>
  <span style="flex: 1; background: var(--style-accent)"></span>
  <span style="flex: 1; background: var(--style-bad)"></span>
</div>

<dl class="gn-kv">
  <div><dt>Owner</dt><dd>Platform team</dd></div>
</dl>

<div class="gn-stat">
  <div class="gn-stat-label">Requests, last 24 hours</div>
  <div class="gn-stat-value">1.98<small>M</small></div>
  <!-- what the figure is read against: a gn-spark or a gn-stackbar -->
  <div class="gn-stat-delta">peak 24.3 req/s</div>
</div>

<div class="gn-segmented" role="group" aria-label="Order">
  <button type="button" aria-pressed="true">By layer</button>
  <button type="button" aria-pressed="false">Most requests</button>
</div>

<aside class="gn-panel">
  <div class="gn-panel-head">
    <h2 class="gn-panel-title">Needs attention</h2>
    <p class="gn-panel-note">2 active incidents</p>
  </div>
  <article class="gn-finding">
    <p class="gn-finding-title">Async audit</p>
    <p class="gn-finding-body">Audit output is spread across feature packages.</p>
  </article>
</aside>
```

- Add `gn-meter-wide` for a bar that fills its box, such as a table cell or
  a tile's foot. Keep bar lengths linear, against the largest item or a
  stated limit.
- A figure is a `gn-stat` holding a `gn-stat-label`, a `gn-stat-value` (a
  unit you have apart goes in `<small>`; a formatted string such as `1.98M`
  goes in whole) and a `gn-stat-delta` line; what it is read against,
  such as a sparkline or a stack bar, goes after the value. As a `button` or
  `a` it opens something, and the kit adds the arrow to its label. `gn-stats` wraps
  figures at their own widths; for a row that spans the page, set the columns
  yourself.
- `gn-kv` keeps each key on one line and right-aligns its value: keep keys
  short, and put a long value under a `gn-subheading` instead.
- A `button` with `gn-link` is a text link that runs an action, such as
  selecting the component a row names.
- A `gn-skeleton` hides its text and shows a block of the same size, so give
  it placeholder text as long as the value to come:
  `<span class="gn-skeleton">00.0K</span>`.
- The kit styles elements, not layout. The page's columns, a side rail, a
  table's column widths and a grid of tiles are your CSS.

Stacks whose Assistant predates `gn-tile`, `gn-chip`, `gn-note`,
`gn-status-pill`, `gn-spark`, `gn-tabs`, `gn-skeleton`,
`gn-subheading`, `gn-meter-wide` and `gn-table-group` leave them unstyled,
and show a `button` with `gn-stat` or `gn-link` as an ordinary button; check
the snapshot and style them with the tokens if so. They also leave a table
as columns on a phone: if a phone snapshot shows them squeezed, put the table
in a container with `overflow-x: auto` and give it a minimum width.

## Avoid the generic tells

An uppercase, letter-spaced kicker above a headline, an oversized hero, a wall
of identical KPI cards or tiles, a box around every section or item, boxes
inside boxes, one-sided accent stripes, coloured or dashed outlines for
state, badges for ordinary metadata, decorative gradients, glows, gradient
text, and numbered markers for content that isn't a sequence.

## Review the snapshot

When a push prints design notes, the Assistant found boxed, dashed or striped
CSS in what you wrote: fix each note and push again before you take the
snapshot.

Look at each snapshot as the reader will, in dark and light mode
(`--theme light`), and fix what reads badly before you hand back:

- Does the opening view answer the question, with loading states resolved?
- Count the borders: is anything boxed inside a box, or outlined that space
  could separate?
- Look at the items a view repeats: does each show something that differs
  from its neighbours, or the same labels and zeros?
- Can the reader find the busiest item, or everything that needs attention,
  in one glance down a column? If the view is a grid of same-sized cards,
  set it as rows.
- When items can be selected, snapshot two selections with `--click`: an
  item that has every field, and one without the optional ones, such as
  live data, incidents or owners. A list the data leaves out must not stop
  the page. The selector must match one element, such as
  `tr[data-id="checkout"]`.
- When the page has a table of measures, snapshot it at phone width too,
  with `--width 390 --scroll-to` and a selector for the table: each row
  shows its name over its figures, and nothing scrolls sideways.
- Is the hierarchy clear from type and space alone?
- Are labels, units and scope readable at the rendered width, and nothing
  truncated or overflowing?
