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
| `gn-segmented`, `gn-btn`, `gn-pick`, `gn-link` | Controls |
| `gn-finding`, `gn-kv`, `gn-meter`, `gn-stackbar`, `gn-caption`, `gn-method` | Findings, key–value lists, inline bars, captions, method notes |

Stacks whose Assistant predates `gn-tile`, `gn-chip`, `gn-note` and
`gn-status-pill` leave them unstyled; check the snapshot and style them with
the tokens if so.

## Avoid the generic tells

An uppercase, letter-spaced kicker above a headline, an oversized hero, a wall
of identical KPI cards, a box around every section or item, boxes inside
boxes, one-sided accent stripes, coloured or dashed outlines for state, badges
for ordinary metadata, decorative gradients, glows, gradient text, and
numbered markers for content that isn't a sequence.

## Review the snapshot

When an HTML push prints design notes, the Assistant found boxed, dashed or
striped CSS in what you wrote: fix each note and push again before you take
the snapshot.

Look at each snapshot as the reader will, in dark and light mode
(`--theme light`), and fix what reads badly before you hand back:

- Does the opening view answer the question, with loading states resolved?
- Count the borders: is anything boxed inside a box, or outlined that space
  could separate?
- Is the hierarchy clear from type and space alone?
- Are labels, units and scope readable at the rendered width, and nothing
  truncated or overflowing?
