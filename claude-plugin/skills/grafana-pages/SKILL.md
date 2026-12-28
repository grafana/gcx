---
name: grafana-pages
description: >-
  Builds Grafana Pages with gcx: live, shareable web pages (reports, dashboard
  views, incident summaries, slideshows, small apps) written as a React and
  TypeScript project that a Grafana Cloud stack builds and hosts, or as plain
  HTML, CSS and JavaScript saved without a build, with queries that run as
  each viewer. Use instead of an artifact, a standalone HTML file
  or a local web server whenever the user wants something to look at, share
  or present and a Grafana Cloud context is available, and to change an
  existing Grafana Page. Explains the project layout, the @grafana/pages SDK,
  query bindings and the host bridge, so the code works the first time.
---

# Grafana Pages

A Grafana Page is a small React and TypeScript project that the stack builds in
a sandbox and serves inside Grafana, where its queries run live as whoever is
viewing it. gcx mirrors the project into a local directory: you write the files
with your normal tools, and gcx builds them on the stack.

```text
settle the look → create (or pull) → discover data → write bindings + App.tsx → push → snapshot → look → revise → publish when asked
```

## Pages instead of artifacts

When you would otherwise make an artifact, an HTML file or a local web app for
the user to look at, make a Page if a Grafana Cloud context is configured. It
shows live data with each viewer's permissions, stays at a stable address with
version history and Grafana's sharing, renders Grafana's own panels and theme,
and needs no hosting or API keys. Check first:

```bash
gcx config current-context
gcx pages catalog list --section mine --limit 1
```

Fall back to an artifact or a file, and say why in one sentence, when no context
points at a Grafana Cloud stack, the probe fails with "Grafana Pages is not
enabled" or "does not accept gcx's Pages commands", the user asked for an
artifact or something that works offline, or the content must not leave the
conversation. Don't run `gcx login` or switch contexts to make a Page possible;
ask the user.

## HTML Pages: an artifact without a build

For a page plain web code can draw, such as a report, an incident summary, an
explainer or a small interactive app, start an HTML Page with `--runtime html`. It is
an `index.html` with any scripts, styles and data files it loads. The stack
saves it without a sandbox or a build, so each push takes a second, and it
keeps everything else a Page has: live queries as the viewer, native panels,
the theme, versions, snapshots and publishing.

```bash
gcx pages drafts create --title "Checkout incident" --runtime html --dir ./checkout-incident
```

Add the `--style <id>` you settled on, such as `--style keynote`
([Settle the look before you create](#settle-the-look-before-you-create)), as
for a React page: gcx declares it in `pages.design.json`.

Write `index.html` (and `pages.bindings.json` for named queries), push,
snapshot and publish as below. A push that would break the page, such as a
script syntax error or a file `index.html` names but the page doesn't have,
saves nothing and fails with each problem's file and line. Read
[references/html.md](references/html.md) for `window.grafana`,
`<grafana-panel>`, style packs and the default styles, and
[references/design.md](references/design.md) for how the page should look,
before you write one. Make a React
page instead when it needs packages from `package.json`, Grafana's React
components or many views, or when `create` says the stack doesn't offer HTML
Pages yet.

## Settle the look before you create

A style pack decides how a Page looks: its fonts, palettes and element kit.
People care how their Page looks, so settle the pack before `drafts create`
makes a new Page, and pass it as `--style <id>`:

| Pack | Look |
|------|------|
| `grafana-native` | Current Grafana: crisp type, deep surfaces, vivid data |
| `developer-minimal` | Precise developer tool: black and white, tight grotesk, one accent |
| `pinstripe` | Modern monochrome Grafana: bold titles, light KPI figures, pinstripe chart fills |
| `fintech-polish` | Crisp surfaces, soft fields of colour and an elegant sans |
| `ai-lab` | Calm research lab: warm neutrals, organic shapes, gentle motion |
| `keynote` | Bold type, generous space and purposeful reveals |
| `newsroom` | Newspaper graphics desk: serif headlines, editorial grid, one highlight colour, annotated charts |
| `field-guide` | Printed field guide: paper, ink and marginal notes |
| `signal-composition` | Experimental editorial composition with one signal colour |
| `gilded-playbill` | Editorial theatre programme: serif figures, gold for committed, ember for demand |
| `toybox` | Rounded type, saturated flat colours and springy play |

The look is settled when the user names or describes one; when a project rule
or your memory records the style they or their team use; when they give a
screenshot, a mockup or a Page to match; when you already made a Page in this
conversation, whose pack the next one keeps; or when they leave the look to
you or want the Page at once. A Page you pull or change keeps the pack in its
`pages.design.json`.

Otherwise ask the user once, before you create the draft or look for data, so
no work waits on the answer: "Which look should the Page have?" Offer the three
or four packs that suit the request, each with a few words on how it looks, the
one you recommend first, then "You choose". Use your question tool when you
have one. After "You choose", or when nobody can answer, as in a scheduled or
headless run, pick the pack that fits and say which you picked. The stack
refuses a pack it doesn't have and names the ones it has.

## Hard rules

- **Write a page, don't describe one.** Done means a pushed build compiles and
  you have looked at a snapshot, or you report exactly what blocked that.
- **Design it, don't box it.** Follow [references/design.md](references/design.md):
  an answer up front, type and space for hierarchy, one level of surfaces, and
  the style pack's kit before your own CSS. No boxes inside boxes.
- **Only discovered data.** Find datasource UIDs, metrics and labels with gcx
  before you bind a query; never invent one.
- **Every live value comes from a named binding** in `pages.bindings.json`, read
  with `useQuery('name')` (`grafana.subscribe('name', …)` in an HTML Page), on
  an element with `data-page-sources='["name"]'`.
  Read [references/data.md](references/data.md) before writing a query.
- **Loading is not zero.** Until a query's `state` is `'done'`, show a loading
  state, never `0` or "No data".
- **Label example data**, and never put it in place of a failed live query.
  Read the viewer from the SDK; never hardcode a name, login or email.
- **Drafts are private; publishing shares.** Publish only when the user asks.
  Viewers can read everything under `src/`: no secrets, no whole data exports.
- **No new dependencies.** The stack builds with what `package.json` lists.
- Keep `PageProvider` and `pageReady()` in `src/main.tsx`; leave
  `packages/pages-sdk/` alone unless the user asks, except for a style pack
  of your own under `packages/pages-sdk/styles/<id>/`, as the SDK's
  `docs/styles.md` describes.

## Working through gcx, not in the sandbox

Each project's `AGENTS.md` is written for Grafana Assistant inside the stack's
sandbox. Its design guidance and the SDK docs apply as written; these parts
don't:

| `AGENTS.md` says | Through gcx |
|------------------|-------------|
| `pnpm add` a package | Not possible; use what `package.json` has |
| `pages create`, `pages rename`, `pages build` | `gcx pages drafts create`; rename with `metadata.name` in `page.json`; `push` builds |
| The screenshot tool, `pages perf` | `gcx pages drafts snapshot`, and `gcx pages drafts serve` to click through a build locally; no performance probe |
| `grafana_exec`, the demo browser, `/workspace/.attachments` | Not available; find data with gcx, copy files into `src/assets/` yourself |

## Workflow

**1. Start or pull the project.**

```bash
gcx pages drafts create --title "Checkout health" --dir ./checkout-health --style <id>
gcx pages drafts pull <page-id-or-url> --dir ./checkout-health-copy
```

`create` opens a private draft in a new conversation, builds the starter and
writes the whole project, with `.gcx-page.json` linking it to the draft; keep
that file. `pull` only reads: it writes a published page's whole project (find
the page with `gcx pages catalog list --section mine`), styles, SDK and images
included. The first `push` from that directory builds a draft from the page,
and publishing the draft makes your changes the page's next version.
`gcx pages drafts pull --dir <dir>` refreshes a directory whose draft changed in
Grafana. To continue a draft started in Grafana, pull its link instead of a
page: its conversation's `.../workspace/<ID>` or the draft's
`.../pages/new/<ID>?page=<PAGE_ID>`. Never write `.gcx-page.json` by hand. A pulled page leaves out its saved `AGENTS.md`, skills and SDK
Markdown docs, listed under `omitted`. Without permission to create pages, or
with a service account, `pull` writes only the text a reader sees and lists
the rest under `omitted`. Don't copy a page with
`gcx resources pull` and `push`: its `Page` objects hold only the catalog
details, not the page. To copy a page to another stack, push its directory
with that stack's `--context`: the first push makes a draft there, later pushes
update it, and `publish` with that context publishes it on that stack.
Datasource UIDs are copied as they are, and gcx can't copy PNG or other binary
files.

**2. Read the project's docs, then find the data.** Read
`packages/pages-sdk/README.md`, `packages/pages-sdk/docs/queries.md` and
`.agents/skills/page-design/SKILL.md`, then the topic docs each part of the page
needs; they match the SDK the page builds with. For an HTML Page, read
[references/html.md](references/html.md) and
[references/design.md](references/design.md) instead. A pulled page has none of
them: work from the SDK's types under `packages/pages-sdk/src/` and the page's
own code instead. There is no `node_modules`
locally, so rely on those docs for props, and on `push` to type-check. With
Node and pnpm installed, `pnpm install --frozen-lockfile` once and then
`pnpm check` type-checks in about a second; push never sends `node_modules`,
and it still runs the build. Test each query before you bind it:

```bash
gcx datasources list -o json
gcx metrics query -d <prometheus-uid> 'sum(rate(http_requests_total{service="checkout"}[5m]))'
gcx logs query -d <loki-uid> '{service="checkout"} |= "error"'
```

**3. Write `pages.bindings.json`, then new modules, then `src/App.tsx`.** Push
sends them together in that order, so the build sees every module
`App.tsx` imports.

**4. Push to build.**

```bash
gcx pages drafts push --dir ./checkout-health
```

Push sends the changed files together and the stack type-checks and builds the page once.
`status: built` means the build is the draft's version. A failed build fails
the command with the compiler's errors and keeps the previous version; fix the
named file and line and push again. `status: saved` means nothing sent changes
the build.

To click through a build, run `gcx pages drafts serve --dir ./checkout-health`
in the background. It serves the latest build on `127.0.0.1` in a sandboxed
frame, as Grafana does, and prints the page's errors and the queries it asks
for. Open its URL in a browser or a browser automation tool to test
interactions and read the console. It has no Grafana, so live data, native
panels and actions are unavailable there: judge those in a snapshot. Run it
again after each push.

**5. Snapshot and look.**

```bash
gcx pages drafts snapshot --dir ./checkout-health --output-dir ./snapshots
gcx pages drafts snapshot --dir ./checkout-health --scroll-to '#errors' --name errors --output-dir ./snapshots
gcx pages drafts snapshot --dir ./q3-review --theme light --click '[aria-label="Next slide"]' --name slide-2 --output-dir ./snapshots
```

A snapshot covers the first 2,400 pixels of the page. With `--click` or
`--scroll-to` it is the 1080-pixel viewport after them, which is how to see a
section further down; give sections ids to scroll to. A selector must match
exactly one element, so give each row or tab an attribute to pick it by, such
as `data-id`. Give each view its own
`--name`, or each snapshot replaces the last. Open the image; don't only
report its path. Check the title and scope, resolved loading states, empty or
erroring panels, truncated labels, contrast, and layout at the width people
will use, and review the design with the checklist in
[references/design.md](references/design.md#review-the-snapshot): boxes
inside boxes, outlines that space could replace, and a hierarchy that type and
space alone make clear. Fix material problems and look again. Keep snapshots outside the
project. A page that fails to render names its reason in the image; a capture
the stack can't make fails with the stack's reason instead (see Errors).

**6. Hand back; publish only when asked.** Give the draft link (`url` from
`create`, `push` or `snapshot`) and two or three sentences on what the page
shows, how to use it and its limits.

```bash
gcx pages drafts publish --dir ./checkout-health --folder <folder-uid> --category report
gcx pages drafts publish --dir ./checkout-health --unlisted --link-sharing
```

A slide deck's presenter notes don't travel with `push` or `pull`. Write them
from a JSON file of `{"<slideId>": "<text>"}` with
`gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json`
(slides left out keep their notes, `""` clears one, `--prune` clears the rest),
read them with `gcx pages drafts speaker-notes get --dir ./q3-review`, and read
a published page's with `gcx pages catalog get <page-id-or-url> --speaker-notes`.
The draft and its published page share the notes, so a change shows in the
presenter view without a publish. Limits: 200 slides, 4,000 characters each.
A first push with another stack's context copies the files without the notes:
bring them with `speaker-notes update --dir <dir> --from-context <source-context> --context <target-context>`.
Write notes only when asked: they replace what someone wrote in Grafana.

`publish` returns the page's `url`, the link to share. A new page needs
`--folder` or `--unlisted`; a pulled or published page becomes its next version
and keeps its folder and sharing. Publishing needs a user identity from
`gcx login`.

## How a page runs

```text
your directory ──push──▶ conversation sandbox ──build──▶ bundle {js, css, bindings}
 viewer's Grafana ──▶ sandboxed iframe ◀── MessageChannel ──▶ host bridge
                      (@grafana/pages SDK)              runs queries as the viewer,
                                                        renders native panels, reviews actions
```

The frame has no credentials, no backend and no network: data comes only
through the bridge. Nested iframes, shared and service workers,
`localStorage`, native form submission and remote fonts or scripts are
blocked. `pageReady()` must run within 15 seconds. Details:
[references/data.md](references/data.md) for bindings and queries,
[references/runtime.md](references/runtime.md) for the build, the frame, the
bridge's messages and the limits.

## Authoring contract

| File | What it is |
|------|------------|
| `page.json` | `{"apiVersion":"grafana.ai/v0alpha1","kind":"Page","metadata":{"name":"<title>","uid":"<uuid>"}}`; rename with `metadata.name`, never change `uid` |
| `pages.bindings.json` | Named queries, `{}` when there are none; see [references/data.md](references/data.md#bindings) |
| `pages.design.json` | Optional style pack, such as `{"style":"keynote"}` |
| `src/App.tsx`, `src/` | The page and its modules |
| `src/assets/`, `assets/`, `public/` | Imported files: images as data URLs, CSV and Markdown as strings, JSON as data |
| `src/pages.ready.json` | Streaming Pages only (`"runtime": "streaming"` in `page.json`, starting at `src/App.js`): the modules that are complete. `push` marks each module it sends; don't edit it |

Only `page.json`, `package.json`, `pnpm-lock.yaml`, `pnpm-workspace.yaml`,
`tsconfig.json`, `pages.bindings.json`, `pages.design.json`,
`pages.packages-lock.yaml`, `AGENTS.md`, `src/`, `packages/`, `public/`,
`assets/` and `.agents/skills/` are saved with a React page; an HTML Page saves
`index.html` and the files beside it that
[references/html.md](references/html.md) lists. gcx pushes UTF-8 text files without NUL bytes, splitting large files
automatically, and PNG, JPEG, GIF, WebP and AVIF images up to 1400 KiB each. Retry an interrupted push to resend
the incomplete file.

```tsx
import { GrafanaPanel, TimeRangePicker, useQuery } from '@grafana/pages';
import { LoadingIndicator } from '@grafana-design/components';

export function App() {
  const requests = useQuery('checkoutRequests');
  return (
    <main style={{ padding: 'calc(var(--grafana-page-spacing) * 3)', color: 'var(--grafana-page-text)' }}>
      <h1>Checkout health</h1>
      <TimeRangePicker />
      <section data-page-sources='["checkoutRequests"]'>
        {requests.state === 'loading' ? <LoadingIndicator /> :
         requests.state === 'error' ? <p>Could not load requests: {requests.error}</p> :
         <GrafanaPanel data={requests} pluginId="timeseries" title="Requests per second" unit="reqps" />}
      </section>
    </main>
  );
}
```

Other SDK features, imported from `@grafana/pages`, with the project doc for
each: theme (`--grafana-page-*` variables, `usePageTheme`; `theme.md`), time
range and navigation (`TimeRangePicker`, `useTimeRange`, `grafana.navigate`;
`controls.md`), panels (`GrafanaPanel`; `panels.md`), state in the link
(`useUrlState`; `url-state.md`), the viewer (`usePageContext`; `viewer.md`),
per-viewer storage (`grafana.userStorage`; `user-storage.md`), downloads
(`downloads.md`), reviewed writes and Slack (`grafana.actions`; `actions.md`),
data outside Grafana (`useMcpTool`; `mcp.md`), Assistant in the page
(`useInlineAssistant`, `usePageTool`; `assistant.md`, `page-tools.md`) and
slideshows (`useSpeakerNotes`, `DemoDeck`; `speaker-notes.md`). Overlays can't
leave the frame, fonts must be bundled (`@fontsource`), and slideshows hide
their controls when `usePageContext().presentationExport` is true.

## Errors

| Message | Meaning | Do |
|---------|---------|----|
| `does not accept gcx's Pages commands yet` | The stack's Assistant predates gcx's Pages client | Fall back to an artifact or file and tell the user |
| `Grafana Pages is not enabled on this stack` | Pages is off for this stack | Same |
| `The page did not build` | Type or build errors, listed | Fix the named file and line, push again |
| `The page failed to render` | The page threw or a query failed at startup, or a `--click` selector matched more than one element | Read the snapshot image, which names the cause, fix, push, snapshot |
| `The page could not be captured` with "the renderer stopped after 60 s" | Page code kept the browser busy, so even the failure image never came: a MutationObserver or `requestAnimationFrame` loop that keeps changing the DOM, many running animations, or long synchronous work | Stop such loops once the page has drawn, push, snapshot; if this build captured before, retry once |
| `The page could not be captured` (other reasons) | The renderer couldn't open the page, or a selector matched nothing | Check startup, queries and the `--click`/`--scroll-to` selectors, push, snapshot |
| `The draft's latest build failed` | Snapshot of a draft whose last push didn't build | Fix the build errors, push, snapshot |
| `The page changed during the capture` | Another push landed meanwhile | Snapshot again |
| `has N unpushed change(s)` | `pull --dir` would overwrite local edits | Push first, or pass `--force` to discard them |
| `not the draft's version yet` | A push built the page but stopped before making the build its version | Run `push` again, then publish |
| `gcx.partial_result` from `list` (exit 4) | Grafana could not list the pages shared in folders | Retry; the other pages are complete |
| `is at version N, and this draft was pulled at version M; push your changes` | Someone published since you pulled, and you have unpushed changes | Push, then publish again: publish merges their version into the draft and the directory |
| `you and the newer version changed the same lines in …` | Publish merged a newer version and both changed the same lines | Resolve every `<<<<<<<` … `>>>>>>>` block in the files it names (keep what the page should have, remove all marker lines), push, publish again; tell the user what you kept |
| `this stack's Grafana Assistant can't merge` | The stack predates merging | Pull into a new directory, reapply, push, publish |
| `need a user identity` (401) | Publishing with a service account | Ask the user to publish, or to run `gcx login` |
| `cannot be pushed: gcx writes UTF-8 text files` | A binary file, invalid UTF-8, or NUL bytes | Use SVG or UTF-8 text without NUL bytes, or drop it |
| `cannot be pushed: gcx writes images of at most 1400 KiB` | An image too large for one write | Shrink it: smaller dimensions, or JPEG or WebP |
| `can't take image files yet` | The stack's Assistant predates image writes | Use SVG, or attach the image in the page's Assistant chat in Grafana |
| `streaming Pages don't bundle image, CSV or JSON imports` | A streaming Page imported an asset | Export the data from a `.js` module, or use a `data:` URL; a pushed image can't be imported there |
| `has no copy on X yet` | Snapshot or publish on a stack the page wasn't copied to | Push with that `--context` first, which copies the page there |
| `this directory follows its page on X` | `pull --dir` with a stack that holds a copy | Pull with the page's own stack, then push to the copy |

Data symptoms, such as zeros while loading or empty panels, are in
[references/data.md](references/data.md#symptoms-and-causes).
