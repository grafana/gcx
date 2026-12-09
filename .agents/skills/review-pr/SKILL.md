---
name: review-pr
description: Review someone else's gcx pull request, produce a ranked report with a verdict, and optionally post it to GitHub as line-anchored inline comments. Covers what to report, in what order, when to stop, how to rank over-engineering findings, how to judge whether a large diff is justified, and how to turn the report into review comments with an APPROVE/COMMENT/REQUEST_CHANGES recommendation. Trigger on "review this PR", "review #NNNN", "code review this branch", "is this diff over-engineered", "post the review", "add review comments to this PR". NOT for self-review before pushing your own work — use contribute for that.
---

# Reviewing a gcx pull request

Use this skill to review work you did not write.

**Read [`REVIEW.md`](../../../REVIEW.md) first.** It is the single home for review policy: what blocks a merge, the screening axes (`Risk`, `Complexity`, `Taste`) and `Recommendation` values, what not to report, convergence and honesty rules, `Codify:` tags, labels, and plain-English comment style. This skill owns execution and GitHub delivery mechanics.

Run the same review whether a human invoked this locally or CI did:

1. Read [`REVIEW.md`](../../../REVIEW.md), the PR diff against its own base, and referenced files (such as `.github/CODEOWNERS` or companion docs) at the **PR head** — not a newer local branch.
2. Run the correctness pass from [`REVIEW.md`](../../../REVIEW.md#the-correctness-pass).
3. Run every trigger that fires in [`self-review.md`](../contribute/references/self-review.md) (read **Evidence discipline** first) plus the compliance hierarchy in [`AGENTS.md`](../../../AGENTS.md#compliance-hierarchy).
4. Format the summary and inline comments per [`REVIEW.md`](../../../REVIEW.md#report-shape).

There is no second reviewer to defer to and no plugin to invoke, on a developer's machine or in the review workflow.

## When a workflow invoked this

Seven things change when no human is present. The rest of the review is the same.

- **Deliver without asking.** The offer below applies when a human can answer. In CI nobody can, and the trigger is the consent. Deliver through *Workflow delivery* below. You do not publish anything yourself.
- **Never approve or request changes.** Post whatever you found as a comment. Whether a finding is cheap enough to merge over is a judgement about the author's time. An unattended run cannot make it.
- **Drop what you could not establish.** Do not label it unverified. No author can answer a speculative finding here, and a wrong one makes them disprove it in public.
- **Use tighter caps**: at most three blocking findings, and eight comments in total. Drop the lowest-ranked findings.
- **Drop style and cleanup-only nits.** In unattended mode, an agent author will spend a commit and CI round on every comment. Keep only findings worth fixing (`**required**` for blockers, `**recommended**` for substantive non-blockers); drop pure style or cleanup nits.
- **Keep `**required**` strictly for blockers.** Never upgrade a `**recommended**` finding into a blocking slot — reserve `**required**` for findings that meet `REVIEW.md`'s blocking criteria, and drop findings that are neither blocking nor worth a `**recommended**` comment.
- **Close the summary with this exact line**:

  > Comment `@claude review` for a fresh review.

Silence is a valid result. If there are no findings, deliver the screening table with `🟢 Ready to merge` and one sentence under `## Summary` explaining why the change is sound, plus the closing line. Never invent a finding.

Silence is not the same as a pass you did not run. If your correctness pass could not complete, say that instead. Never deliver "no findings" for a review that did not happen.

When the prompt provides a previous review commit and open findings, follow the re-review convergence rule in [`REVIEW.md`](../../../REVIEW.md#rules-that-keep-the-report-honest): diff `<previous review commit>..<review head>` scoped to the PR's own diff (`git diff origin/main...<review head>` — never `HEAD`, which is the merge commit in CI) to verify each prior finding and review only the PR's new delta, reporting briefly in the summary which earlier findings are addressed and which still stand.

### Workflow delivery

Return the review as this run's structured output:

```json
{"review": {"body": "<the summary>", "recommendation": "ready_to_merge", "comments": []}}
```

`body` is the summary. `recommendation` is the machine-readable verdict enum matching the screening table (`ready_to_merge`, `needs_tweaks`, `needs_discussion`, `needs_rework`, or `does_not_fit`), which the workflow uses to set `status/*` and `rating/*` labels. `comments` carries the inline findings, mapped exactly as in *Mechanics* below: `path`, `line`, `side` and `body` on each one, plus `start_line` and `start_side` for a range. A complete review that found nothing keeps its short summary and an empty `comments` array. If your correctness pass could not complete, return `{"review": null}`; that is not a clean review, and the workflow fails the run instead of publishing one.

Anchor every line — and read referenced files such as `.github/CODEOWNERS` or companion docs — against the **PR head**, not a newer local branch. A workflow run checks out the merge ref, and its line numbers can differ from the head's. *Mechanics* below has the commands for checking.

**Publish nothing in this mode** — not through `gh`, not through an inline-comment tool, not as a PR comment. The workflow submits the payload as one `COMMENT` review against the commit it gave you, appends its own run marker, updates the PR's `status/*` and `rating/*` labels from `recommendation`, and checks GitHub's response before the job goes green. There is no marker for you to carry and no label for you to set directly.

## Offering to post the review

After the report, offer to post it to the PR as inline comments. Do not post without an explicit yes. The comments are public, they carry the invoker's name, they land on someone else's PR, and you cannot undo them quietly.

Present the event choice with a recommendation and the reason for it:

| Review findings (inline or in summary) | Recommend |
|---|---|
| No `**required**` findings, no other findings | `APPROVE` |
| No `**required**` findings, only non-blocking findings | `APPROVE` with the comments attached |
| `**required**` findings, all cheap to fix, none a regression to shipped behaviour | `COMMENT` |
| Any `**required**` regression, safety defect, or expensive fix | `REQUEST_CHANGES` |

State the recommendation, then let the invoker choose. The report's verdict judges the code. The event judges a colleague's work, and that choice is theirs.

### Mechanics

One `POST` creates the whole review, both the summary body and every inline comment. The author then gets one notification instead of ten. Pass the JSON directly on stdin; the tracked allowlist grants no file-write permission. A quoted heredoc keeps backticks, dollar signs, and suggestions literal:

```bash
gh api repos/grafana/gcx/pulls/{n}/reviews -X POST --input - <<'REVIEW_JSON'
{
  "event": "COMMENT",
  "commit_id": "<reviewed head SHA>",
  "body": "<the summary>",
  "comments": []
}
REVIEW_JSON
```

Replace the placeholders, use the chosen event for a human-invoked review, and put the inline findings in `comments`. Leave it empty for a clean review. Keep the endpoint first, unquoted, and followed by `-X POST`, matching the review permission in `.claude/settings.json`. Record the returned review ID. If publication is denied, stop and report the failed command. Do not retry through scripts, post test comments, or switch to a regular PR comment.

Each comment needs `path`, `line`, and `side`. Use `RIGHT` for the file after the change. A range also needs `start_line` and `start_side`.

**Check every line number against the PR head.** Diff line numbers are different, and a wrong anchor puts the comment on unrelated code:

```bash
git fetch origin pull/{n}/head:refs/pr/{n}
git show "refs/pr/{n}:path/to/file.go" | grep -n "<the code you are commenting on>"
```

The line must fall inside a diff hunk. Context lines inside a hunk are valid. GitHub rejects lines outside every hunk. A `suggestion` block replaces exactly the lines you anchor it to, so match the indentation of the target. Go files use tabs.

Report sections split like this. Line-specific blocking and non-blocking findings become inline comments at the symbol each one names (do not repeat them in the summary body). Sections 1, 2, any cross-cutting or unanchorable findings (sections 3 and 4), and sections 5 and 6 become the summary body.
