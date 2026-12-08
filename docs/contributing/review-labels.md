# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) maintains two mutually exclusive label namespaces on non-draft pull requests so authors and reviewers can tell at a glance whose court the ball is in and what the latest automated review concluded.

## Label namespaces

### Status (`status/*`)

Exactly one `status/*` label is present on an active non-draft PR (bot PRs other than `grafana-assistant-ops[bot]` are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Waiting on automated Claude review (or new commits were pushed since the last review). |
| `status/needs-author` | Automated review flagged tweaks, rework, or product-fit issues, or a CI check already failed on the reviewed commit. |
| `status/needs-reviewer` | Automated review passed (or raised an open discussion item) with no failed CI checks; ready for human review. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum returned by automated review (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to (when no CI check failed) |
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
status/needs-agent   ◄── set sequentially inside claude-review before Claude runs
     │
     ├──► ready_to_merge / needs_discussion
     │      ├──► no failed CI checks ──► status/needs-reviewer + rating/<value>
     │      └──► failed CI check     ──► status/needs-author   + rating/<value>
     │
     └──► needs_tweaks / needs_rework / does_not_fit
            ──► status/needs-author + rating/<value>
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

- **No parallel race:** Setting `status/needs-agent` before a review runs sequentially inside `claude-review` before `Publish review`. `pr-review-labels` only runs on `synchronize` (after checking the event's head SHA still matches the PR's current head) and `converted_to_draft`.
- **Red CI at publish time:** Before applying `status/needs-reviewer`, `Publish review` inspects `check-runs` on the reviewed commit. If any non-review CI check has already failed, it preserves Claude's `rating/*` label and routes status to `status/needs-author`.
- **New push during an active review:** `synchronize` clears `rating/*` and sets `status/needs-agent`. When the in-flight review finishes on the older commit, the workflow still posts the review with a warning but skips writing labels so stale ratings never overwrite `status/needs-agent`.
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
