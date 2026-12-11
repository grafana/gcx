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

A Grafana Page is a live web page on your Grafana data, such as a report, an incident summary, or a slideshow. It's a small React and TypeScript project that your stack builds and serves in Grafana, where its queries run as each viewer. Use `gcx` to write a page in a local directory, with your own editor or a coding agent, and let the stack build it. **Pages commands are experimental and require Grafana Cloud.**

## Before you begin

- [Configure a gcx context](../../configuration/) for a Grafana Cloud stack with Grafana Pages enabled and a version of Grafana Assistant that accepts gcx's Pages commands.
- To publish or pull a published page, sign in with `gcx login`. A service account token can build new drafts, but can't publish or edit published pages.

`gcx pages catalog` finds and reads published pages. `gcx pages drafts` writes, builds, and publishes the pages you work on in a local directory. Commands use your selected context. Add `--context CONTEXT` to select another context. These commands don't run Grafana Assistant.

## Start a page

Create a draft page and write its project into a new directory:

```shell
gcx pages drafts create --title "Checkout health" --dir ./checkout-health
```

The directory holds the whole project: `page.json`, `pages.bindings.json` for the page's queries, `src/App.tsx`, and the Pages SDK with its documentation under `packages/pages-sdk/`. Start with `packages/pages-sdk/README.md`. The `.gcx-page.json` file links the directory to the draft; keep it.

The draft is private to you until you publish it.

## Build and check the page

To build the page and check how it renders, follow these steps:

1. Add a named query to `pages.bindings.json`. Replace `DATASOURCE_UID` with the UID of a Prometheus data source:

   ```json
   {
     "requests": {
       "title": "Checkout requests per second",
       "datasourceUid": "DATASOURCE_UID",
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

   Push sends the files that changed. If the page doesn't build, the command lists the type and build errors, and the draft keeps its previous version.

1. Render the latest build, with live data, as an image:

   ```shell
   gcx pages drafts snapshot --dir ./checkout-health --output-dir ./snapshots
   ```

1. Open the image and check the layout and data. A page that builds can still render incorrectly.

The output of `push` includes the draft's address in Grafana.

## Change a published page

Download a published page's source:

```shell
gcx pages catalog list --section mine
gcx pages drafts pull PAGE --dir ./checkout-health-copy
```

Replace `PAGE` with the page's ID or link. The directory must be new or empty. `pull` only reads: it writes the page's whole project, including its styles, the Pages SDK under `packages/`, and its images. It leaves out the page's saved agent guidance and the SDK's Markdown docs, which another person may have written, and lists them under `omitted` in JSON or YAML output. The stack builds a draft with the template's guidance.

Downloading the whole project needs permission to create pages. Without it, or with a service account token, `pull` writes only the page's source text, as a reader sees it, and lists the files it left out under `omitted`.

Edit the files, then push. The first push builds a draft from the page and sends only the files you changed; it refuses if someone published a newer version since you pulled. Check the draft as before. Publishing it makes your changes the page's next version.

If the draft changes in Grafana, for example when you ask Grafana Assistant to change it, download it again before you edit:

```shell
gcx pages drafts pull --dir ./checkout-health-copy
```

This refuses while the directory has changes you haven't pushed. Push them first, or add `--force` to discard them.

`gcx resources pull` also downloads published pages, as `Page` objects, but those hold only a page's catalog details: its title, description, category, and tags. To copy or change a page, use `gcx pages drafts pull` and `gcx pages drafts push`, not `gcx resources push`.

## Publish the page

Publishing shares the page:

```shell
gcx pages drafts publish --dir ./checkout-health --folder FOLDER_UID --category report
```

Everyone who can view the folder can open the page. To publish without a folder, use `--unlisted`: only you can open the page, unless you add `--link-sharing` to let anyone in your organization with the link open it.

Publishing uses the draft's last successful build, not your local files. If the directory has changes you haven't pushed, `publish` warns you and publishes the earlier build, so push first.

A page you pulled, or published before, keeps its folder, the people it's shared with, and its link sharing, and earlier versions stay in its history. Publish it without `--folder`, `--unlisted`, or `--link-sharing`. To move it to another folder, use Grafana.

## Change who can open an unlisted page

An unlisted page opens for you, the people you share it with, and, with link sharing, anyone in your organization who has its link. To see who it's shared with, with which role, and whether link sharing is on and until when:

```shell
gcx pages catalog sharing get PAGE
```

Only the page's author sees who it's shared with. Someone it's shared with sees their own role instead.

As the author, change the sharing by naming what changes; people and settings you leave out stay as they are:

```shell
gcx pages catalog sharing update PAGE --add-user LOGIN --role editor
gcx pages catalog sharing update PAGE --link-sharing --link-expires 2027-01-31 --dry-run
gcx pages catalog sharing update PAGE --link-sharing=false --remove-user LOGIN
```

Replace `PAGE` with the page's ID and `LOGIN` with a person's Grafana login. A viewer can open the page; an editor can also change its content. A link can expire within 365 days, or `never`. Add `--dry-run` to see the result without changing anything. Only the page's author can change its sharing, and the change takes effect without a publish. The folder's permissions share a page in a folder.

To see a published page's versions, including who published each version and what changed, starting with the newest one, run:

```shell
gcx pages catalog list-versions PAGE
```

Add `--limit 0` to list up to 1,000 versions.

## Copy a page to another stack

Copy a page to another stack, for example from production to a test stack, by pushing its directory with the other stack's context:

```shell
gcx pages drafts pull PAGE --dir ./checkout-health --context production
gcx pages drafts push --dir ./checkout-health --context staging
gcx pages drafts publish --dir ./checkout-health --context staging --folder FOLDER_UID
```

The first push with another stack's context makes a draft there and writes the directory's files into it. The copy keeps that stack's Pages SDK and agent guidance. `.gcx-page.json` records the copy, so later pushes with that context send only the files you changed, and `publish` with that context publishes the copy as that stack's page.

A deck's presenter notes aren't part of its source, so `push` copies the page's files without them. Copy the notes after the first push with the other stack's context:

```shell
gcx pages drafts speaker-notes update --dir ./checkout-health --from-context production --context staging
```

With `--from-context` instead of `--file`, `update` reads the notes of the page on that context's stack and writes them to the copy. Run it again when the notes change. Add `--prune` to also clear notes the copy has for slides that have none on the other stack.

To keep the stacks in step, edit the directory, then push and publish with each context. Download changes made in Grafana with the page's own stack, the one you pulled it from or created it on; `pull --dir` with another stack's context refuses.

Datasource UIDs are copied as they are. Check that each `datasourceUid` in `pages.bindings.json`, and any UID in the page's code, names the intended datasource on the other stack. A page whose datasources have the same UIDs on both stacks stays in step without changes.

gcx writes text files only, so it can't copy a page with images such as PNG files. Use SVG instead.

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

Slides the file leaves out keep their notes, and an empty string clears a slide's notes. Add `--prune` to clear the notes of every slide the file leaves out. The result lists the slides it `set`, `cleared` and left `unchanged`. A page holds notes for at most 200 slides, 4,000 characters each, and a slide ID is 1 to 64 letters, digits, underscores, dots, or hyphens. If someone else edits the notes in Grafana meanwhile, whoever saves last wins.

The directory needs a draft: for a page you pulled, push a change first (a push with no changes makes no draft). To read the notes of a published page, use `gcx pages catalog get PAGE --speaker-notes`.

## Use Pages with coding agents

The `grafana-pages` agent skill explains the page project, the SDK, query bindings, and how pages run, and asks agents to build a Page instead of an artifact or a standalone HTML file when your stack has Pages. To install it, refer to [Use gcx with agents](../../use-gcx-with-agents/).

## Limits

- `push` writes text files of up to 120 KiB. Use SVG for images you add, and for images in a page you copy to another stack.
- Pages build with the packages in the project's `package.json`; gcx can't install others.
- A page runs in an isolated frame without network access. Its data comes from its queries, which run as each viewer.
