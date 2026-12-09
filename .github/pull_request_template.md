### What

<!-- Summarize the change in 1–2 sentences. Include command output, a diff sketch, file/call tree, or screenshot when it makes the change clearer. -->

### Why

<!-- What problem this solves; link the issue or RFC that asked for it. When the PR settles or changes a decision, write "Chose X over Y because Z" (squash-merge keeps this as the permanent commit record). -->

### How to test

<!-- Numbered steps a reviewer can run on a fresh checkout, plus what checks ran (e.g. mise run all / mise run gate) and what was not tested. -->

### Reviewer notes

<!--
Fill in the table so reviewers can gauge risk, scope, and judgment calls in seconds.
Add Guardrails if this PR adds a test, lint, or check to prevent a class of issue from recurring.

| Dimension | Rating | Notes |
| --- | --- | --- |
| **Risk** | `🟢 low` \| `🔴 high` | breaking change, migration, or one-way door revert cannot undo |
| **Impact** | `🟢 low` \| `🔴 high` | commands, providers, or users affected |
| **Taste** | `🟢 low` \| `🔴 high` | UX, naming, output shape, or API judgment calls |

**Guardrails** *(optional — bullet list, or a table with columns `Issue | Check | Notes`)*
- ...

For high-risk or large (>500 lines) PRs, also add:
- **Main decisions:** key tradeoffs and links to docs they change
- **Contentious points:** anything unusual a reviewer will ask "why like this?" about
- **Must check:** specific breaking contracts, migrations, or security-sensitive spots to confirm
- **Where to focus:** High / Medium / Skim paths in this diff
-->
