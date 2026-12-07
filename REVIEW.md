# Reviewing a gcx pull request

This document owns the review policy for `grafana/gcx`: what blocks a merge, how to size a PR for human reviewers, what not to report, and how to write comments. Execution and GitHub delivery mechanics live in [`.agents/skills/review-pr/SKILL.md`](.agents/skills/review-pr/SKILL.md).

Run the checks where they already live rather than inventing parallel checklists:

- [`.agents/skills/contribute/references/self-review.md`](.agents/skills/contribute/references/self-review.md). Read **Evidence discipline** first — it sets what a finding may conclude. Then run every trigger that fires for the diff: [T12](.agents/skills/contribute/references/self-review.md#t12-over-engineering) covers over-engineering, [T5](.agents/skills/contribute/references/self-review.md#t5-shared-infrastructure) covers code duplicating shared infrastructure, and [T11](.agents/skills/contribute/references/self-review.md#t11-docs-rfcs-and-skills) covers non-mechanisable doc-maintenance checks (provider-vs-core placement, RFC amendments, one-home rule, companion doc routing, drift allowances, and skill routing).
- [`AGENTS.md`](AGENTS.md), for the compliance hierarchy. Check every level in order.

Authors run the same triggers before they push. Assume they did. Treat what you find as missed, not as dismissed.

## The correctness pass

**You owe every PR a correctness pass, and you run it yourself.** Read the diff for the defects a reviewer is here to catch: a nil or error path that returns the wrong value, a boundary the change moved, a resource that leaks on the failure branch, concurrent access the diff introduced, and a call whose behaviour the diff changed without changing its callers.

Then run the fired triggers above plus the compliance hierarchy. Together they are the whole review.

## What blocks a merge here

The severity split matters more than any single finding. Reserve the blocking tier for four things:

1. **A violation of a rule in `ARCHITECTURE.md § Rules` or `DESIGN.md`.** A violation copied from existing code still counts: existing violations are tracked debt, not precedent. Two cases recur. The agent output contract: a command declared `finite` in `cmd/gcx/root/testdata/output_classes.json` must write exactly one JSON value to stdout (a flag that writes a file and leaves stdout empty breaks that contract). Stream routing: a status line or a fallback notice on stdout lands inside a user's redirected output.
2. **A regression to a released command surface.** A removed or narrowed flag value, a changed exit code, or a changed output shape that existing `--json` or `--jq` callers depend on. The surface is stable within a major version.
3. **Behaviour that changes inside a diff the author describes as a refactor.**
4. **A credential that escapes.** An error message that quotes a token, an authorization code, or a password. A prompt that leaves one in the terminal input queue when the flow exits early, where the shell then reads it. Where a diff adds a control for this, check that it runs on every exit path and not only on success.

Report findings about naming, structure, minor local duplication, and test shape as nits, even when the argument for them is strong (re-implementing shared core infrastructure from T5 is a blocker).

## Do not report

- Anything CI already enforces: `mise run lint`, the test suite, the `Documentation` build, `validate-skills`, the conformance and doc-drift suites in `cmd/gcx/root/` (including `docdrift_test.go` and `optionspattern_test.go`), PR title format, and the PR body template check.
- The generated release snapshot `docs/sources/cli-reference.md`, and anything in `vendor/`.
- Missing test coverage in files the diff did not touch.
- Restating the PR's intent or reciting passing CI checks and passing criteria.
- Process narration: never list checks you verified and did not report, and never note that the review runner cannot build or run tests (CI owns builds and tests).

## Report shape

Lead with a compact screening table so a human reviewer knows in seconds how much attention the PR needs and where to look. Use `##` headings for sections and bullet lists for findings. Skip any section that has nothing to say; a clean review is just the screening table and one sentence under `## Summary` explaining why the change is sound.

1. **Screening table.** Rate three binary axes (`🟢 low` or `🔴 high`), judging the change itself rather than its line count, plus one `Recommendation` row:

   | Dimension | Rating | Notes |
   | --- | --- | --- |
   | **Risk** | `🟢 low` \| `🔴 high` | 3–6 words when `high` (note `one-way door` when applicable); blank when `low` |
   | **Complexity** | `🟢 low` \| `🔴 high` | 3–6 words when `high`; blank when `low` |
   | **Taste** | `🟢 low` \| `🔴 high` | 3–6 words when `high`; blank when `low` |
   | **Recommendation** | `🟢 Ready to merge` \| `🟡 Needs a few tweaks` \| `🟡 Needs discussion` \| `🔴 Needs rework` \| `🔴 Does not fit gcx` | short phrase on what drives it |

   - **Risk** is `🔴 high` when touching public contracts or CLI flags, config formats, auth, permissions, secrets, trust-boundary parsing, shared core code, or any one-way door that revert cannot undo (such as frozen CLI surface or `internal/skills/testdata/shipped_skills.txt`).
   - **Complexity** is `🔴 high` when spanning multiple components, adding an abstraction, or needing more than three sentences to explain.
   - **Taste** is `🔴 high` when more than one reasonable choice exists in UX, output shape, naming, or API design.
   - **Recommendation** values (never write "Approving" unless the GitHub review event is `APPROVE`): `🟢 Ready to merge` (no blockers; safe to approve), `🟡 Needs a few tweaks` (sound approach; small localized fixes), `🟡 Needs discussion` (unsettled taste, contract, or product call for a human), `🔴 Needs rework` (fundamental defect, wrong layer, or wrong merge order), `🔴 Does not fit gcx` (fails `VISION.md` product fit).
2. **`## Summary`.** One to three short sentences stating what drives the recommendation and, if you would merge a reduced version, how much smaller it is. Do not recap the PR's intent or open with praise.
3. **`## Blocking`.** Short bullet list of cross-cutting or unanchorable blockers only — anchor line-specific blockers inline as `**required**` instead of repeating them here. Blockers cover: correctness bugs, regressions to shipped behaviour, safety defects, violations of `ARCHITECTURE.md` or `DESIGN.md`, behaviour changes inside a described refactor, calls to symbols that do not exist, and over-engineering from T12 and T5. Omit this section when no cross-cutting blocker remains.
4. **`## Other findings`.** Short bullet list of cross-cutting or unanchorable non-blockers, worst first (anchor line-specific ones inline). Include documentation that contradicts the code it describes and doc-maintenance violations from T11 (placement, RFC amendments, one-home duplication, or missing companion doc updates). Omit this section when no cross-cutting non-blocker remains.
5. **`## Fix summary`.** One ordered list of deletions and merges when multiple findings share a root fix. Omit when there are no blockers or a single inline comment already carries the fix.
6. **`## Codify suggestions`.** Short bullet list of `Codify: <one-line rule>` items when the review catches a recurring mechanical defect that a deterministic check in `cmd/gcx/root/` could enforce with low false positives. Omit when none applies.

## Rules that keep the report honest

**One finding per code unit, not per check.** Name the symbol, file, or flag. Two findings that name the same symbol are one finding. Combine them and list every check the unit trips. State the count as evidence. Never split one unit across sections.

**Flag the class of bug, not one line at a time.** When the same defect appears in several places in the diff, anchor one site and list the other sites in the same comment (`also flow.go:160, gcom.go:145`) so the author fixes the whole class in one pass.

**Separate pre-existing bugs from introduced ones.** If you notice a bug the PR did not introduce, label it `**pre-existing**` so it does not read as the author's regression.

**Rank over-engineering findings by lock-in.** Lock-in is what the thing costs to remove after release:

1. Exported API with fewer than two callers
2. User-visible surface: flags, output shape, command paths
3. Internal structure: duplicate types, thin wrappers, copied code
4. Tests and unreachable branches

Break ties by line count. Cap over-engineering findings at six. Move the lowest-ranked ones to section 4 as one-line nits.

**Give one remedy, not one per finding.** Section 5 is an ordered list of deletions and merges when several findings collapse into one smaller change. State the resulting size change against the real diff size.

**Say what would overturn each blocking finding.** Look for the author's reasoning before you write, and give them a specific question to answer instead of a verdict to argue with.

**A large diff is not always an unjustified one.** A three-command feature with real client tests is legitimately large. Judge the diff against its problem, not against a line count.

**Order blocking findings by severity.** A regression to shipped behaviour outranks a violation a maintainer can waive in the PR. Say which is which.

**Converge on re-reviews.** On a follow-up review, diff only the PR's own changes since the last reviewed commit (`git diff <previous review commit>..<review head>` scoped to the PR's diff `git diff origin/main...<review head>`, never `HEAD` which in CI is the merge commit and includes unrelated `main` changes; if a rebase rewrote history, use `git range-diff` or inspect only hunks in `git diff origin/main...<review head>`). Never repeat an earlier finding as a new comment, and after three review rounds stop piling on minor findings — ask the author to step back and reconsider the approach if blockers remain.

## Inline comments, labels, and language

Never paste long prose into a review thread:

- Write two to four sentences. Start with the mechanism. End with the ask.
- Turn "what would overturn this" into a question the author can answer.
- Start with a bold label that says what the author must do.
- Use a `suggestion` block for any concrete one-line change (match indentation; Go files use tabs).
- State conclusions, not process. Do not open with a compliment.

| Tier | Label | Means |
|---|---|---|
| Blocking | `**required**` | fix before merge |
| Non-blocking | `**recommended**` | should fix, does not block the merge |
| Non-blocking | `**followup**` | fine to defer to its own PR |
| Non-blocking | `**nit**` | take it or leave it |

Written out:

> **required** — this returns on every `readLine` error, not just the `Close` one the comment describes. …

Label a `**followup**` finding `**nit**` when it is small enough to fix in the same sitting. Where the author may ignore a `**nit**`, say so in the text as well as the label. Only label a comment `**required**` when it meets the blocking criteria above. Only include a severity-count line in the summary body when comments mix multiple labels and the count aids triage.

Write prose for a busy colleague scanning the PR: lead with the action or defect, use short bullets over paragraphs, keep sentences short with one idea each, use active voice and plain words, skip filler and compliments, and avoid hyphenated compounds where a simpler phrase works. (This applies to prose, not identifiers, code comments, diffs, or quoted output.)
