# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) is gated on the [`CI`](../../.github/workflows/ci.yaml) workflow and maintains two mutually exclusive label namespaces on non-draft pull requests so authors and reviewers can tell at a glance whose court the ball is in and what the latest automated review concluded.

## Label namespaces

### Status (`status/*`)

Exactly one `status/*` label is present on an active non-draft PR (bot PRs other than `grafana-assistant-ops[bot]` and fork PRs are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Waiting on automated Claude review (or new commits were pushed since the last review). |
| `status/needs-author` | CI failed, or automated review flagged tweaks, rework, or product-fit issues for the PR author to address. |
| `status/needs-reviewer` | CI is green and automated review passed (or raised an open discussion item); ready for human review. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum returned by automated review (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to (when CI is green) |
| --- | --- | --- |
| `rating/ready-to-merge` | `ready_to_merge` | `status/needs-reviewer` |
| `rating/needs-tweaks` | `needs_tweaks` | `status/needs-author` |
| `rating/needs-discussion` | `needs_discussion` | `status/needs-reviewer` |
| `rating/needs-rework` | `needs_rework` | `status/needs-author` |
| `rating/does-not-fit` | `does_not_fit` | `status/needs-author` |

## Lifecycle

```text
PR opened / ready_for_review / push
     │
     ▼
  CI runs
     ├──► CI failed  ──► status/needs-author (zero Claude spend)
     └──► CI green:
            ├──► 0 prior Claude reviews
            │      ──► status/needs-agent ──► automated review runs
            │            ├──► ready_to_merge / needs_discussion
            │            │      ──► status/needs-reviewer + rating/<value>
            │            └──► needs_tweaks / needs_rework / does_not_fit
            │                   ──► status/needs-author   + rating/<value>
            └──► already reviewed once
                   ──► status/needs-agent (waits for `@claude review`)

Author pushes commits (synchronize) ──► clears rating/*, sets status/needs-agent
Author comments `@claude review`    ──► status/needs-agent ──► automated re-review
PR converted to draft               ──► clears status/* and rating/*
```

## Edge cases

- **No parallel race:** Setting `status/needs-agent` before a review runs sequentially inside `claude-review` before `Publish review`. `pr-review-labels` only runs on `synchronize` (after checking the event's head SHA still matches the PR's current head) and `converted_to_draft`.
- **Manual `@claude review` on red CI:** Even if someone triggers `@claude review` while CI is failing, `Publish review` keeps Claude's `rating/*` label but routes status to `status/needs-author` instead of `status/needs-reviewer`.
- **New push during an active review:** `synchronize` clears `rating/*` and sets `status/needs-agent`. When the in-flight review finishes on the older commit, the workflow still posts the review with a warning but skips writing labels so stale ratings never overwrite `status/needs-agent`.
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
