# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) embeds its structured `recommendation` enum in the bot review's HTML marker (`<!-- gcx-claude-review:<run_id>:<attempt>:<recommendation> -->`). A single level-triggered reconciler job (`pr-review-labels`) reads live GitHub state and maintains two mutually exclusive label namespaces on non-draft same-repo pull requests.

## Label namespaces

### Status (`status/*`)

Exactly one `status/*` label is present on an active non-draft same-repo PR (bot PRs other than `grafana-assistant-ops[bot]` and fork PRs are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Waiting on automated Claude review for the current head commit, or required CI checks (`Documentation`, `Linters`, `Tests`) had not finished when the review published. |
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

Every label write goes through the single `pr-review-labels` job (no PR checkout, no Vault secrets, one per-PR concurrency group). Each run recomputes desired labels from scratch using three live reads:

```text
Live PR state (.state, .draft, .head.sha, .head.repo.full_name, .user)
  ├──► fork or non-allowlisted bot  ──► skip (no label writes)
  ├──► draft or closed              ──► clear all status/* and rating/*
  └──► open non-draft same-repo PR:
         read latest bot review marker on head.sha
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

- **Immediate events:** `pr-review-labels` runs after `claude-review` on `opened`, `ready_for_review`, and `@claude review`, and immediately on `synchronize` and `converted_to_draft`.
- **Late CI sweep:** When Claude finishes before required CI checks complete, the PR stays on `status/needs-agent` + `rating/*`. A scheduled sweep runs every 15 minutes (`schedule`) to reconcile open PRs carrying both `status/needs-agent` and a `rating/*` label without re-running Claude. Maintainers can also trigger `workflow_dispatch` (for a specific `pr_number`, or blank to run the sweep immediately).
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
