# Requests for Comments

RFCs record engineering proposals and design decisions: the problem, user experience, technical design, tradeoffs, and open questions. Browse [this directory](.) for the records. Current rules live in [ARCHITECTURE.md](../../ARCHITECTURE.md), [DESIGN.md](../../DESIGN.md), and the [architecture](../architecture/) and [design](../design/) guides; an RFC records why a design was chosen, not the current rulebook.

## Authoring and maintenance

Follow the [contribution workflow](../../CONTRIBUTING.md#contributing-code) to determine whether an RFC is needed and obtain the applicable maintainer agreement. An RFC records design and scope decisions for implementation PRs. Developers choose their own implementation and planning approach. Start agent-assisted contribution work with [`contribute`](../../.agents/skills/contribute/SKILL.md).

### Files and headings

Name each RFC `YYYY-MM-DD-<slug>.md`, using the date the RFC was first committed and a short, specific slug (for example `2026-09-04-fleet-via-collector-app-proxy.md`). Title it `# <Title>`, without a number. Refer to other RFCs by linked title, not by number. Do not maintain a separate RFC list or copy status into other documents.

### Status

Record status near the title as `**Status**: <value>`, using exactly one of:

| Status | Meaning |
| --- | --- |
| `open` | Proposed or being built. The design is not yet fully implemented. |
| `accepted` | Fully implemented in the codebase. Set it in the PR that completes the implementation, citing the code. |
| `superseded` | Replaced by another RFC. Add `**Superseded by**: [<Title>](<file>)`. |

Approval of a design does not make it `accepted`; an approved but partly built design stays `open`. When a later RFC replaces only part of an accepted RFC, keep the older one `accepted` and add `**Amended by**: [<Title>](<file>)`; the newer RFC names what it changes with `**Amends**:` or `**Supersedes**:`.

### Amendments

Classify a change to an RFC's design against the version reviewers agreed to:

- **Minor:** keeps every agreed contract and boundary. Examples: renaming a command, flag, or field without changing its behavior; adjusting a default, message, or limit within the stated contract; resolving an open question consistently with the stated design; deferring one listed item; correcting facts and links.
- **Significant:** changes what a reviewer approved. Examples: changing command placement or grammar, output shape, exit codes, or confirmation semantics; changing a configuration schema or migration path; changing layering, registration, transport, authentication, or secret handling; adding or removing a goal; reversing a stated decision or a rejected alternative.

When unsure, ask whether someone who approved the RFC would need to review it again. If so, the change is significant.

| RFC status | Minor change | Significant change |
| --- | --- | --- |
| `open` | Edit the RFC in place. | Edit the RFC in place and get the change reviewed as a design change in the PR. |
| `accepted` | Add a one-line `> **Implementation note:**` under the status block. | Write a new RFC that amends or supersedes it, and link both ways. |

When an implementation changes a shared pattern, also update the architecture or design guide that owns the rule; the RFC keeps the rationale. Keep later revisions of an RFC in the same file.

### Deletion

Delete RFCs that are retired, abandoned, or superseded and no longer needed for context rather than keeping dead records; Git history keeps the record. Remove or repoint every link to a deleted RFC in the same change. Delete an `open` RFC only with the agreement of its author or a maintainer.

## Skills

The repository provides these contributor skills:

- [create-rfc](../../.agents/skills/create-rfc/SKILL.md): research and develop a proposal through review, using the [Rust-based template](../../.agents/skills/create-rfc/references/rfc-template.md).
- [review-rfc](../../.agents/skills/review-rfc/SKILL.md): review claims, scope, rules, consistency, and structure before sharing or acceptance.
- [update-rfc](../../.agents/skills/update-rfc/SKILL.md): detect divergence between an RFC and its implementation and route it by the amendment rules above.

Use the template for new proposals and adapt its depth to the change. Historical records may retain their original structure and decision context; moving or renaming a record does not change its status or ratify its proposals.

These workflows do not authorize implementation or publication. RFCs and their examples must be suitable for this public repository; restricted research belongs outside the checkout.
