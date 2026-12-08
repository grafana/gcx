# Pull request review labels

Automated review in [`.github/workflows/claude-code-review.yml`](../../.github/workflows/claude-code-review.yml) maintains two mutually exclusive label namespaces on non-draft pull requests so authors and reviewers can tell at a glance whose court the ball is in and what the latest automated review concluded.

## Label namespaces

### Status (`status/*`)

Exactly one `status/*` label is present on an active non-draft same-repo PR (bot PRs other than `grafana-assistant-ops[bot]` and fork `pull_request` events — which receive a read-only `GITHUB_TOKEN` — are skipped):

| Label | Meaning |
| --- | --- |
| `status/needs-agent` | Waiting on automated Claude review, new commits were pushed since the last review, or required CI checks (`Documentation`, `Linters`, `Tests`) had not finished when the review published. |
| `status/needs-author` | Automated review flagged tweaks, rework, or product-fit issues, or a required CI check (`Documentation`, `Linters`, `Tests`) failed on the reviewed commit. |
| `status/needs-reviewer` | Automated review passed (or raised an open discussion item) and all required CI checks (`Documentation`, `Linters`, `Tests`) passed; ready for human review. |

### Rating (`rating/*`)

Set deterministically from the structured `recommendation` enum returned by automated review (matching the screening table in [`REVIEW.md`](../../REVIEW.md#report-shape)):

| Label | `recommendation` enum | Routes status to (when required CI passes) |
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
     │      ├──► required CI passed        ──► status/needs-reviewer + rating/<value>
     │      ├──► required CI failed        ──► status/needs-author   + rating/<value>
     │      └──► required CI pending/error ──► status/needs-agent    + rating/<value>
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

- **No parallel race & live draft checks:** Setting `status/needs-agent` before a review runs sequentially inside `claude-review` before `Publish review`, and both jobs inspect live PR `.state` and `.draft` before mutating labels so draft/closed PRs never receive review labels and delayed `converted_to_draft` or `synchronize` events cannot wipe labels on ready or already-reviewed PRs.
- **Required CI gate:** Before applying `status/needs-reviewer`, `Publish review` evaluates the latest run of each required check (`Documentation`, `Linters`, `Tests`) on `REVIEW_HEAD`, polling briefly if they are still running. Advisory checks (such as `PR body follows template`) never block `status/needs-reviewer`; failed required checks route to `status/needs-author`; pending/unreadable required checks stay on `status/needs-agent`.
- **New push during an active review:** `synchronize` clears `rating/*` and sets `status/needs-agent`. When the in-flight review finishes on the older commit, the workflow still posts the review with a warning but skips writing labels so stale ratings never overwrite `status/needs-agent`.
- **Unrelated labels:** Labels outside `status/*` and `rating/*` (such as `type/*`, `no-assign`, `no-shuffle`) are never modified.
