---
name: release
description: Tag and release a new gcx version. Use when the user wants to cut a release, tag a version, run the release process, or says "release patch/minor/major".
---

# Releasing gcx

## Customer communications

For every major release, or minor release containing breaking changes, prepare customer communications as part of the release:

- Use [grafana-product:whats-new](https://github.com/grafana/ai-kit/tree/main/plugins/grafana-product/skills/whats-new) for new or improved capabilities.
- Use [grafana-product:whats-next](https://github.com/grafana/ai-kit/tree/main/plugins/grafana-product/skills/whats-next) for breaking changes, deprecations, removals, or disruptive behaviour changes.
- If both apply, prepare separate entries.

Before running the release command, review the changes since the previous release to identify the required entries. Inspect source PRs and compatibility changes rather than relying solely on commit prefixes or generated release notes. Reuse existing contributions where appropriate.

Read the relevant upstream skill and its required references, using `gh` to retrieve them if they are not installed. Follow their content and formatting guidance, but override their advance-notice timing: prepare the content during the release, without requiring a 2–4 week lead time or delaying the release to create one. Describe the actual release timing; do not present an already available change as upcoming.

Include affected users, exact before/after behaviour, and concrete migration instructions for breaking changes. Verify CMS metadata rather than treating a gcx version as a Grafana self-managed release version.

## Release

Automated via `mise run tag`. Requires `claude` CLI; [`svu`](https://github.com/caarlos0/svu) comes from `mise install`.

```bash
mise run tag -- patch   # or minor, major
```

This generates a changelog entry (via Claude), updates `CHANGELOG.md` and `.release-notes.md`,
and runs `mise run docs:refresh -- vX.Y.Z` to generate the CLI and configuration
references from the current checkout with the upcoming version. It commits these
changes together on a `release/vX.Y.Z` branch and pushes the branch. Then:

1. Open a PR (the script prints the exact command). Review the changelog and the
   generated changes to `docs/sources/cli-reference.md` and
   `docs/sources/configuration.md`, run the repository's required checks, and merge it.
2. After merge, tag the commit on main and push the tag:
   ```bash
   git checkout main && git pull
   git tag v0.X.Y
   git push origin v0.X.Y
   ```

The tag push triggers the GoReleaser workflow.

## Release the SDK

Release `extsdk` alongside gcx when it has changed since the last gcx release; [extsdk/CONTRIBUTING.md](../../../extsdk/CONTRIBUTING.md#releasing-extsdk) owns the process. Check with `git log "$(svu current)"..origin/main -- extsdk`, and if nothing changed, skip this section.

1. In the release PR, make sure SDK changes appear in `CHANGELOG.md` and `.release-notes.md` as their own bullets prefixed with `[extsdk]`.
2. After pushing the gcx tag, tag the module as `extsdk/vX.Y.Z`, versioned from the latest `extsdk/v*` tag (`git tag -l 'extsdk/v*' --sort=-version:refname | head -1`).

If release code changes during review, rerun `mise run docs:refresh -- vX.Y.Z`
with the upcoming version and commit the updated references to the same PR.
Without a version argument, `mise run docs:refresh` uses the latest published
stable release; use that only for standalone documentation updates.

## Contribution handoff

Before declaring the release complete, report the `extsdk` tag you pushed, or why none was needed, and report the required contributions' draft paths and CMS submission/publication status. If submission is outstanding, name the comms owner and remaining action; a local draft alone is not a submitted contribution. If no contribution is required, state why.
