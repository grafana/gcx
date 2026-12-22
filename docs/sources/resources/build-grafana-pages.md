---
title: Build Grafana Pages
description: Use gcx to write a Grafana Page as a local React project, build it on your Grafana Cloud stack, check how it renders, and publish it, with your editor or a coding agent.
labels:
  products:
    - cloud
  stage: experimental
keywords:
  - gcx
  - assistant
  - pages
weight: 110
---

# Build Grafana Pages

A Grafana Page is a live web page on your Grafana data, such as a report, an incident summary, or a slideshow. It's a small React and TypeScript project that your stack builds and serves in Grafana, where its queries run as each viewer. Use `gcx` to write a page in a local directory, with your own editor or a coding agent, and let the stack build it.

{{< admonition type="note" >}}
Pages commands are experimental and require Grafana Cloud.
{{< /admonition >}}

## Before you begin

Before you begin, [Configure a gcx context](../../configuration/) for a Grafana Cloud stack with Grafana Pages enabled and a version of Grafana Assistant that accepts gcx's Pages commands. Commands use your selected context. To use another context, add `--context <CONTEXT>`.

To publish or pull a published page, sign in with `gcx login`. A service account token can build new drafts, but can't publish or edit published pages.

## What you can do with gcx

`gcx pages` has two command groups:

- `gcx pages catalog` finds and reads published pages.
- `gcx pages drafts` writes, builds, and publishes the pages you work on in a local directory.

You write the code, by hand or with a coding agent, and your stack builds and serves it. These commands don't run Grafana Assistant.

With `gcx`, you can:

- **[Start a page](#start-a-page):** `gcx pages drafts create` creates a private draft and writes its React project, including the Pages SDK and its docs, to a new directory.
- **[Build and check the page](#build-and-check-the-page):** `gcx pages drafts push` uploads your changes and builds the page on your stack, and lists type and build errors if it fails. `gcx pages drafts snapshot` renders the latest build, with live data, as an image you can check. To click through the build in your own browser, with its developer tools, [preview it locally](#preview-a-build-locally) with `gcx pages drafts serve`.
- **[Change a published page](#change-a-published-page):** `gcx pages catalog list` finds the page, `gcx pages drafts pull` downloads its source, and `push` builds your edits as a draft without changing the published version.
- **[Publish the page](#publish-the-page):** `gcx pages drafts publish` shares the draft's last successful build in a folder, or as an unlisted page. `gcx pages catalog list-versions` shows who published each version and what changed.
- **[Copy a page to another stack](#copy-a-page-to-another-stack):** Push the same directory with another stack's `--context`, for example to copy a page from production to a test stack and keep the two in sync.
- **[Write a deck's presenter notes](#write-a-decks-presenter-notes):** `gcx pages drafts speaker-notes update` and `get` write and read a slide deck's notes, which change in the presenter view straight away, without a publish.
- **[Use Pages with coding agents](#use-pages-with-coding-agents):** The `grafana-pages` agent skill teaches agents the page project, the SDK, and query bindings, so they build a Page that works.

## Start a page

Create a draft page and write its project into a new directory:

```shell
gcx pages drafts create --title "Checkout health" --dir ./checkout-health
```

The directory holds the whole project:

- `page.json`
- `pages.bindings.json`, for the page's queries
- `src/App.tsx`
- The Pages SDK and its documentation, under `packages/pages-sdk/`. Start with `packages/pages-sdk/README.md`.
- `.gcx-page.json`, which links the directory to the draft. Don't delete it.

The draft is private to you until you publish it.

## Build and check the page

To build the page and check how it renders, follow these steps:

1. Add a named query to `pages.bindings.json`. Replace `<DATASOURCE_UID>` with the UID of a Prometheus data source:

   ```json
   {
     "requests": {
       "title": "Checkout requests per second",
       "datasourceUid": "<DATASOURCE_UID>",
       "query": { "expr": "sum(rate(http_requests_total{service=\"checkout\"}[5m]))", "range": true }
     }
   }
   ```

1. Show it in `src/App.tsx`:

   ```tsx
   import { GrafanaPanel, TimeRangePicker, useQuery } from '@grafana/pages';

   export function App() {
     const requests = useQuery('requests');
     return (
       <main>
         <h1>Checkout health</h1>
         <TimeRangePicker />
         <div data-page-sources='["requests"]'>
           <GrafanaPanel data={requests} pluginId="timeseries" title="Requests per second" />
         </div>
       </main>
     );
   }
   ```

1. Build it on your stack:

   ```shell
   gcx pages drafts push --dir ./checkout-health
   ```

   `push` uploads the files that changed together, so the stack usually builds the page once, and prints the draft's address in Grafana. Large files, or an older version of Grafana Assistant, can trigger more than one build. If the page doesn't build, the command lists the type and build errors, and the draft keeps its previous version.

1. Render the latest build, with live data, as an image:

   ```shell
   gcx pages drafts snapshot --dir ./checkout-health --output-dir ./snapshots
   ```

   The image covers the first 2,400 pixels of the page. To see a section further down, or the view after selecting a tab, pass `--scroll-to` or `--click` with a CSS selector, which captures the visible 1,080 pixels there. Give each view its own `--name` so the images don't replace each other:

   ```shell
   gcx pages drafts snapshot --dir ./checkout-health --scroll-to '#errors' --name errors --output-dir ./snapshots
   ```

1. Open the image and check the layout and data. A page that builds can still render incorrectly.

   If the stack can't capture the page, the command says why and what to do. For example, the snapshot fails after 60 seconds when page code keeps the browser busy, such as a loop that keeps changing the page after it has drawn.

### Preview a build locally

To click through the latest build in your own browser, and use its developer tools, serve it locally:

```shell
gcx pages drafts serve --dir ./checkout-health
```

The command prints a `127.0.0.1` address and runs until you stop it. The page runs in a sandboxed frame, as in Grafana, and the command prints what the page reports, such as its errors. The preview has no connection to Grafana after it downloads the build: queries, native panels and Grafana actions show that they need Grafana, so use `snapshot` to check the page with live data. After a push, run `serve` again to see the new build.

## Change a published page

To modify a published page, follow these steps:

1. List your published pages to find the one you want to change:

   ```shell
   gcx pages catalog list --section mine
   ```

1. Download the page's source into a new or empty directory. Replace `<PAGE>` with the page's ID or link:

   ```shell
   gcx pages drafts pull <PAGE> --dir ./checkout-health-copy
   ```

   `pull` doesn't change anything in Grafana. It writes the page's whole project, including its styles, the Pages SDK under `packages/`, and its images. It leaves out the page's saved agent guidance and the SDK's Markdown docs, which another person may have written, and lists them under `omitted` in JSON or YAML output. The stack builds a draft with the template's guidance.

   To download the whole project, you need permission to create pages. Without it, or with a service account token, `pull` writes only the page's source text, as a reader sees it, and lists the files it left out under `omitted`.

1. Edit the files.

1. Push your changes:

   ```shell
   gcx pages drafts push --dir ./checkout-health-copy
   ```

   The first push builds a draft from the page and uploads only the files you changed. It fails if someone published a newer version since you pulled.

1. Check the draft, as in [Build and check the page](#build-and-check-the-page).

1. [Publish the page](#publish-the-page). Your changes become the page's next version.

If the draft changes in Grafana, for example when you ask Grafana Assistant to change it, download it again before you edit:

```shell
gcx pages drafts pull --dir ./checkout-health-copy
```

This fails while the directory has changes you haven't pushed. Push them first, or add `--force` to discard them.

To keep working locally on a draft you started in Grafana, pull it by its link: its conversation's link, such as `https://<stack>/a/grafana-assistant-app/workspace/<ID>`, or the draft's own link, which ends in `pages/new/<ID>?page=<PAGE_ID>`:

```shell
gcx pages drafts pull "<DRAFT_LINK>" --dir ./checkout-health-draft
```

Push and publish then continue that draft. If someone published the page since the draft started, publishing merges their version into it first. When a conversation has more than one page, add `?page=<PAGE_ID>` to its link.

`gcx resources pull` also downloads published pages as `Page` objects, but those hold only a page's catalog details: its title, description, category, and tags. To copy or change a page, use `gcx pages drafts pull` and `gcx pages drafts push`, not `gcx resources push`.

## Publish the page

To share the page, publish it to a folder:

```shell
gcx pages drafts publish --dir ./checkout-health --folder <FOLDER_UID> --category report
```

Everyone who can view the folder can open the page. To publish without a folder, use `--unlisted`. Only you can open an unlisted page, unless you add `--link-sharing` to let anyone in your organization with the link open it.

`publish` uses the draft's last successful build, not your local files. If the directory has changes you haven't pushed, `publish` warns you and publishes the earlier build, so push first.

If someone published a newer version of the page since your draft started, `publish` first merges it into your draft and into your directory, so neither version's changes are lost, and then publishes the merged build. Push your changes before you publish: `publish` won't merge into a directory with unpushed changes. Where you both changed the same lines, `publish` stops and lists the files, which hold both versions between `<<<<<<<` and `>>>>>>>` markers. Resolve them, push, and publish again. The stack must run a Grafana Assistant that can merge versions; otherwise pull the page into a new directory, reapply your changes, push, and publish.

A page you pulled, or published before, keeps its folder and sharing, and earlier versions stay in its history. To change its folder or sharing, change them in Grafana, then publish without `--folder`, `--unlisted`, or `--link-sharing`.

To list a published page's versions, newest first, with who published each one and what changed, run:

```shell
gcx pages catalog list-versions <PAGE>
```

Add `--limit 0` to list up to 1,000 versions.

Structured output (`-o json`, `-o yaml`, or agent mode) is a `gcx.list` envelope: the versions are under `items`, `metadata` says whether `--limit` cut the history, and `metadata.context.pageId` is the page's ID.

## Copy a page to another stack

To copy a page to another stack, for example from production to a test stack, push its directory with the other stack's context:

```shell
gcx pages drafts pull <PAGE> --dir ./checkout-health --context production
gcx pages drafts push --dir ./checkout-health --context staging
gcx pages drafts publish --dir ./checkout-health --context staging --folder <FOLDER_UID>
```

The first push with another stack's context creates a draft there and writes the directory's files into it. The copy keeps that stack's Pages SDK and agent guidance, and takes the page's own style pack under `packages/pages-sdk/styles/`, which no other stack has. `.gcx-page.json` records the copy, so later pushes with that context upload only the files you changed, and `publish` with that context publishes the copy as that stack's page.

`push` doesn't copy a deck's presenter notes. After the first push with the other stack's context, copy them:

```shell
gcx pages drafts speaker-notes update --dir ./checkout-health --from-context production --context staging
```

With `--from-context` instead of `--file`, `update` reads the notes of the page on that context's stack and writes them to the copy. Run it again when the notes change. Add `--prune` to also clear notes the copy has for slides that have none on the other stack.

To keep the stacks in sync, edit the directory, then push and publish with each context. To download changes made in Grafana, use the context of the page's own stack, the one you pulled it from or created it on. `pull --dir` fails with any other context.

Data source UIDs are copied as they are. Check that each `datasourceUid` in `pages.bindings.json`, and any UID in the page's code, points to the intended data source on the other stack. If the data sources have the same UIDs on both stacks, the page needs no changes.

gcx writes text files and PNG, JPEG, GIF, WebP and AVIF images of at most 1,400 KiB each. It can't copy a page with other binary files.

## Write a deck's presenter notes

A slide deck's presenter notes aren't part of its source, so `push` and `pull` don't carry them. Write them with `speaker-notes`. The draft and its published page share one set of notes, so a change shows in the page's presenter view straight away, without a publish.

Put the notes in a JSON file that maps slide IDs to text:

```json
{
  "intro": "Welcome everyone. Say who you are.",
  "demo": "Open the checkout dashboard. Pause on the latency panel."
}
```

```shell
gcx pages drafts speaker-notes update --dir ./q3-review --file notes.json
gcx pages drafts speaker-notes get --dir ./q3-review
```

Slides the file leaves out keep their notes, and an empty string clears a slide's notes. Add `--prune` to clear the notes of every slide the file leaves out. The result lists the slides it `set`, `cleared`, and left `unchanged`. If someone else edits the notes in Grafana at the same time, the last save wins.

Notes have these limits:

- A page holds notes for at most 200 slides.
- Each slide's notes hold at most 4,000 characters.
- A slide ID is 1 to 64 letters, digits, underscores, dots, or hyphens.

The directory needs a draft. For a page you pulled, push a change first, because a push with no changes doesn't create a draft. To read the notes of a published page, use `gcx pages catalog get <PAGE> --speaker-notes`.

## Use Pages with coding agents

The `grafana-pages` agent skill explains the page project, the SDK, query bindings, and how pages run. It also tells agents to build a Page instead of an artifact or a standalone HTML file when your stack has Pages. To install it, refer to [Use gcx with agents](../../use-gcx-with-agents/).

## Limits

The following limits apply:

- `push` uploads UTF-8 text files without NUL bytes, splitting large files automatically, and PNG, JPEG, GIF, WebP and AVIF images. If an upload is interrupted, run `push` again to resend the incomplete file. The draft keeps its previous version until the completed upload builds.
- Keep each image you add under 1,400 KiB. Use SVG on a stack whose Grafana Assistant can't take image files yet.
- Some stacks create streaming Pages, whose `page.json` has `"runtime": "streaming"` and which start at `src/App.js`. A streaming Page shows each module once `src/pages.ready.json` marks it complete. `push` marks every module it uploads, so don't edit that file. A streaming Page can't import images, CSV or JSON: export the data from a `.js` module, or use a `data:` URL.
- Pages build with the packages in the project's `package.json`. gcx can't install others.
- A page runs in an isolated frame without network access. Its data comes from its queries, which run as each viewer.
