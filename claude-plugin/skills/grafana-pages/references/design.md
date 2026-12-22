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
  service, team or component, carries its name, one measure the reader can
  compare across items, drawn as a sparkline, bar or figure, and a flag only
  where something is wrong. Drop text that repeats on every item, zeros
  included: "0 incidents" on twenty tiles hides the two that have one.
- Suit the form to the role, so the page isn't a wall of identical tiles: a
  sentence with the finding over unboxed figures, tiles for things to pick
  from, rows for things to compare, lanes for layers or stages, and what
  needs attention beside the main view, where a selection's detail can
  replace it.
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
- Show state with a status dot or pill and its label, and selection with an
  accent tint; never colour, thicken or dash an outline to mean something.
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
| `gn-panel`, `gn-panel-head`, `gn-panel-title`, `gn-panel-note` | A raised surface for one view; flat when nested |
| `gn-stats`, `gn-stat`, `gn-stat-label`, `gn-stat-value`, `gn-stat-delta`, `gn-delta` | Headline figures and their changes |
| `gn-table`, `gn-num`, `gn-cell-sub` | Data tables with selectable rows |
| `gn-status` (`-good`, `-warn`, `-bad`, `-pill`), `gn-status-dot` | Labelled status |
| `gn-tile`, `gn-tile-title`, `gn-tile-note`, `gn-tile-foot` | Tinted tiles for items in a grid or map, selectable as buttons |
| `gn-chip`, `gn-note` (`-warn`, `-bad`) | Compact pills; a tinted note beside the evidence |
| `gn-spark`, `gn-spark-area` | A sparkline in a tile, row or figure |
| `gn-lanes`, `gn-lane`, `gn-lane-label`, `gn-lane-name`, `gn-lane-sub`, `gn-lane-body` | Layers, stages or groups as labelled rows on a spine |
| `gn-tabs`, `gn-segmented`, `gn-btn`, `gn-pick`, `gn-link` | Controls; `gn-tabs` holds `role="tab"` buttons |
| `gn-finding`, `gn-kv`, `gn-meter`, `gn-stackbar`, `gn-caption`, `gn-method` | Findings, key–value lists, inline bars, captions, method notes |
| `gn-skeleton` | Stands in for a value that is still loading |

A sparkline is an `svg` that stretches to its box, with the line as a path
and an optional area under it; `--gn-spark-color` recolours it:

```html
<svg class="gn-spark" viewBox="0 0 100 28" preserveAspectRatio="none" role="img" aria-label="Commits per week, 13 weeks">
  <path class="gn-spark-area" d="M0 20 L50 8 L100 14 L100 28 L0 28 Z" />
  <path d="M0 20 L50 8 L100 14" />
</svg>
```

A lane pairs a label with its items; `--gn-lane-color` colours its dot:

```html
<div class="gn-lanes">
  <section class="gn-lane" style="--gn-lane-color: var(--style-series-1)">
    <div class="gn-lane-label">
      <h3 class="gn-lane-name">Products</h3>
      <p class="gn-lane-sub">What people use</p>
    </div>
    <div class="gn-lane-body"><!-- tiles, chips or rows --></div>
  </section>
</div>
```

A figure that opens something is a `button` or `a` with `gn-stat`; its label
gets an arrow.

Stacks whose Assistant predates `gn-tile`, `gn-chip`, `gn-note`,
`gn-status-pill`, `gn-spark`, `gn-lanes`, `gn-tabs` and `gn-skeleton` leave
them unstyled; check the snapshot and style them with the tokens if so.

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
- Is the hierarchy clear from type and space alone?
- Are labels, units and scope readable at the rendered width, and nothing
  truncated or overflowing?
