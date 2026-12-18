# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) embeds its structured `recommendation` enum in the bot review's HTML marker (`<!-- gcx-claude-review:<run_id>:<attempt>:<recommendation> -->`). A single level-triggered reconciler job (`pr-review-labels`) reads live GitHub state and maintains one review status label and one rating label on open same-repo pull requests.

## Label namespaces

### Status

Once `pr-review-labels` has run on an open same-repo PR, it keeps exactly one of these three labels on it (fork PRs and bot PRs other than `grafana-assistant-ops[bot]` are skipped). It never touches other `status/*` labels, such as `status/stale` (see [Stale items (issues)](#stale-items-issues)) or the issue labels `status/needs-triage` and `status/accepted`:

| Label | Meaning |
| --- | --- |
| `status/needs-agent-review` | Head commit has no automated Claude review yet (e.g. after pushing new commits — comment `@claude review` to re-run), or required CI checks (`Documentation`, `Linters`, `Tests`) had not finished when the review published. |
| `status/needs-author` | The PR is a draft, automated review flagged tweaks or rework, or a required CI check (`Documentation`, `Linters`, `Tests`) failed on the current head commit. |
| `status/needs-reviewer` | Automated review passed (or raised an open discussion item) and all required CI checks (`Documentation`, `Linters`, `Tests`) passed on the current head commit; ready for human review. Also set when the review found the change doesn't fit gcx, whatever CI says: the author can't fix that, so a maintainer decides. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum saved in the latest bot review on `head.sha` (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to (when required CI passes) |
| --- | --- | --- |
| `rating/ready-to-merge` | `ready_to_merge` | `status/needs-reviewer` |
| `rating/needs-tweaks` | `needs_tweaks` | `status/needs-author` |
| `rating/needs-discussion` | `needs_discussion` | `status/needs-reviewer` |
| `rating/needs-rework` | `needs_rework` | `status/needs-author` |
| `rating/does-not-fit` | `does_not_fit` | `status/needs-reviewer` (regardless of CI) |

## Reconciliation model

Every label write goes through the single `pr-review-labels` job under one per-PR concurrency group (`pr-review-labels-<number>`, no PR checkout, no Vault secrets). Each run recomputes desired labels from scratch using live GitHub state and re-checks `.head.sha` immediately before mutating labels:

```text
Live PR state (.state, .draft, .head.sha, .head.repo.full_name, .user)
  ├──► fork or non-allowlisted bot  ──► skip (no label writes)
  ├──► closed                       ──► clear review status and rating/*
  ├──► open draft                   ──► status/needs-author (no rating)
  └──► open non-draft same-repo PR:
         read latest bot review marker at end of body on head.sha
           ├──► none for head.sha   ──► status/needs-agent-review
           ├──► needs_tweaks | needs_rework
           │      ──► status/needs-author + rating/<value>
           ├──► does_not_fit        ──► status/needs-reviewer + rating/does-not-fit
           └──► ready_to_merge | needs_discussion:
                  read latest required check-runs (Documentation, Linters, Tests) on head.sha
                    ├──► pass               ──► status/needs-reviewer + rating/<value>
                    ├──► fail               ──► status/needs-author   + rating/<value>
                    └──► pending/unreadable ──► status/needs-agent-review + rating/<value>
```

## Triggers and manual refresh

- **Immediate events:** `pr-review-labels` runs after `claude-review` completes on `opened`, `ready_for_review`, and `@claude review`, and immediately on `synchronize` and `converted_to_draft`. Closing or merging a PR does not trigger the workflow (labels on closed PRs are cleared only if reconciled via `workflow_dispatch`).
- **Late CI or flaky re-runs:** When Claude finishes before required CI checks complete (or after a flaky check is re-run green on the same commit), run `workflow_dispatch` with `pr_number` to recompute labels from the saved review marker and current CI checks without re-running Claude.
- **Unrelated labels:** Only `status/needs-agent-review`, `status/needs-author`, `status/needs-reviewer` and `rating/*` are modified (plus the retired `status/needs-agent`, if a PR still has it). `status/stale` and `status/frozen` belong to the [stale workflow](#stale-items-issues); `type/*`, `no-assign` and `no-shuffle` are never touched either.

## Stale items (issues)

Two workflows act on issues that carry `status/needs-author`, meaning we are waiting on the person who opened the issue. Pull requests are not covered yet: the stale job ignores them, and `status/stale` on a PR is still set by hand.

| Event | What happens | Workflow |
| --- | --- | --- |
| 30 days without activity | Adds `status/stale` and comments with what happens next. | [`stale.yml`](../../.github/workflows/stale.yml) |
| 14 more days without activity | Closes the issue as not planned and comments how to reopen it. | [`stale.yml`](../../.github/workflows/stale.yml) |
| The opener comments | Removes `status/needs-author` and `status/stale`, adds `status/needs-triage`. An issue closed with `status/stale` is reopened first. | [`issue-author-reply.yml`](../../.github/workflows/issue-author-reply.yml) |

- **Any activity resets the timer**, including comments, label edits and bot comments. Issues go stale later than 30 days, never earlier.
- **Only the opener's reply hands the issue back.** If a maintainer asked someone else, relabel the issue by hand.
- **Issues waiting on maintainers never go stale.** That covers `status/needs-triage`, `status/in-discussion`, `status/needs-rfc` and `status/accepted`.
- **`status/frozen` opts an issue out.** Only maintainers apply it; the stale job skips issues that carry it.
- **Stranded `status/stale`.** Moving an issue off `status/needs-author` by hand leaves `status/stale` in place. The job no longer touches it; remove the label by hand.

To switch the jobs off, run `gh workflow disable stale.yml` and `gh workflow disable issue-author-reply.yml`. To undo the closes, list them with `gh search issues --repo grafana/gcx is:closed label:status/stale`, then reopen each issue and remove `status/stale`.
