# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) embeds its structured `recommendation` enum in the bot review's HTML marker (`<!-- gcx-claude-review:<run_id>:<attempt>:<recommendation> -->`). A single level-triggered reconciler job (`pr-review-labels`) reads live GitHub state and maintains two mutually exclusive label namespaces on non-draft same-repo pull requests.

## Label namespaces

### Status (`status/*`)

Once `pr-review-labels` has run on an active non-draft same-repo PR, it maintains a single `status/*` label (fork PRs and bot PRs other than `grafana-assistant-ops[bot]` are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Head commit has no automated Claude review yet (e.g. after pushing new commits — comment `@claude review` to re-run), or required CI checks (`Documentation`, `Linters`, `Tests`) had not finished when the review published. |
| `status/needs-author` | Automated review flagged tweaks, rework, or product-fit issues, or a required CI check (`Documentation`, `Linters`, `Tests`) failed on the current head commit. |
| `status/needs-reviewer` | Automated review passed (or raised an open discussion item) and all required CI checks (`Documentation`, `Linters`, `Tests`) passed on the current head commit; ready for human review. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum saved in the latest bot review on `head.sha` (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to (when required CI passes) |
| --- | --- | --- |
| `rating/ready-to-merge` | `ready_to_merge` | `status/needs-reviewer` |
| `rating/needs-tweaks` | `needs_tweaks` | `status/needs-author` |
| `rating/needs-discussion` | `needs_discussion` | `status/needs-reviewer` |
| `rating/needs-rework` | `needs_rework` | `status/needs-author` |
| `rating/does-not-fit` | `does_not_fit` | `status/needs-author` |

## Reconciliation model

Every label write goes through the single `pr-review-labels` job (no PR checkout, no Vault secrets). Event-driven runs serialize per PR (`pr-review-labels-<number>`); the scheduled sweep runs under `pr-review-labels-sweep` and re-checks `.head.sha` immediately before writing labels so it cannot overwrite a concurrent `synchronize` reset. Each run recomputes desired labels from scratch using live GitHub state:

```text
Live PR state (.state, .draft, .head.sha, .head.repo.full_name, .user)
  ├──► fork or non-allowlisted bot  ──► skip (no label writes)
  ├──► draft or closed              ──► clear all status/* and rating/*
  └──► open non-draft same-repo PR:
         read latest bot review marker at end of body on head.sha
           ├──► none for head.sha   ──► status/needs-agent
           ├──► needs_tweaks | needs_rework | does_not_fit
           │      ──► status/needs-author + rating/<value>
           └──► ready_to_merge | needs_discussion:
                  read latest required check-runs (Documentation, Linters, Tests) on head.sha
                    ├──► pass               ──► status/needs-reviewer + rating/<value>
                    ├──► fail               ──► status/needs-author   + rating/<value>
                    └──► pending/unreadable ──► status/needs-agent    + rating/<value>
```

## Triggers and late CI

- **Immediate events:** `pr-review-labels` runs after `claude-review` completes on `opened`, `ready_for_review`, and `@claude review`, and immediately on `synchronize` and `converted_to_draft`. Closing or merging a PR does not trigger the workflow (labels on closed PRs are cleared only if reconciled via `workflow_dispatch`).
- **Late CI & flaky re-run sweep:** A scheduled sweep runs every 15 minutes (`schedule`) over open PRs with `rating/ready-to-merge` or `rating/needs-discussion` that are not yet on `status/needs-reviewer`. This picks up both late CI completion (`status/needs-agent`) and flaky CI re-runs that turned green (`status/needs-author`) without re-running Claude. Maintainers can also trigger `workflow_dispatch` (for a specific `pr_number`, or blank to run the sweep immediately).
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
