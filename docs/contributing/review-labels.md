# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) maintains two mutually exclusive label namespaces on non-draft pull requests so authors and reviewers can tell at a glance whose court the ball is in and what the latest automated review concluded.

## Label namespaces

### Status (`status/*`)

Exactly one `status/*` label is present on an active non-draft PR (bot PRs other than `grafana-assistant-ops[bot]` are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Waiting on automated Claude review (or new commits were pushed since the last review). |
| `status/needs-author` | Automated review flagged tweaks, rework, or product-fit issues for the PR author to address. |
| `status/needs-reviewer` | Automated review passed (or raised an open discussion item); ready for human review. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum returned by automated review (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to |
| --- | --- | --- |
| `rating/ready-to-merge` | `ready_to_merge` | `status/needs-reviewer` |
| `rating/needs-tweaks` | `needs_tweaks` | `status/needs-author` |
| `rating/needs-discussion` | `needs_discussion` | `status/needs-reviewer` |
| `rating/needs-rework` | `needs_rework` | `status/needs-author` |
| `rating/does-not-fit` | `does_not_fit` | `status/needs-author` |

## Lifecycle

```text
PR opened (non-draft) / ready_for_review
     │
     ▼
status/needs-agent   ◄── automated review runs
     │
     ├──► ready_to_merge / needs_discussion
     │      ──► status/needs-reviewer + rating/<value>
     │
     └──► needs_tweaks / needs_rework / does_not_fit
            ──► status/needs-author   + rating/<value>
                  │
                  │  author pushes commits (synchronize)
                  ▼
            status/needs-agent   (stale rating/* cleared; no auto re-review)
                  │
                  │  author comments `@claude review`
                  ▼
            status/needs-agent   ──► automated re-review ──► updates status/* + rating/*

Any state ──(converted_to_draft)──► clears status/* and rating/*
```

## Edge cases

- **New push during an active review:** `synchronize` clears `rating/*` and sets `status/needs-agent`. When the in-flight review finishes on the older commit, the workflow still posts the review with a warning but skips writing labels so stale ratings never overwrite `status/needs-agent`.
- **Re-review trigger:** Pushing commits resets labels only; it does not auto-run automated review. Comment `@claude review` when ready for a fresh pass.
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
