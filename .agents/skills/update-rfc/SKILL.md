---
name: update-rfc
description: Detect where an implementation diverges from its RFC and route each divergence by the RFC amendment rules - amend an open RFC in place, draft a new RFC for a significant change to an accepted one, update the architecture or design guide when a shared pattern changed, and set the status the code supports. Run when explicitly instructed to check or update an RFC against an implementation.
---

# Update RFC

Compare an RFC with the code that implements it, classify each divergence, and route it to the right home. An RFC records a design decision and its rationale; it is not a log of shipped state. Do not rewrite an RFC to describe what the code happens to do.

This is a public repository. Use public evidence or independently developed material suitable for public review. Keep restricted research outside the checkout; removing links or attribution does not make internal findings publishable. Follow the [RFC conventions](../../../docs/rfcs/README.md) for status values, amendment rules, and the definition of minor and significant changes.

## Invocation

Run on an explicit instruction to check or update an RFC against an implementation, including a combined request such as "verify the implementation and update the RFC." Completing implementation alone is not authorization to run this skill.

## Locate the RFC and implementation

Read repository guidance, the target RFC, and the supplied implementation references. Follow existing links to locate the relevant RFC when none is named. Ask only if multiple plausible documents imply materially different scope. If no matching RFC exists, report that and leave files unchanged; suggest `create-rfc` when the change needs one.

Establish the implementation boundary: change or commit range, affected code and configuration, and any recorded verification. Prefer focused reads of the interfaces and behaviors the RFC specifies over a repository-wide audit. For command-surface claims, build the binary and check `bin/gcx help-tree`; for architectural claims, check the named types, packages, and registration paths in Go source.

## Detect divergence

List the RFC's load-bearing decisions: commands, flags, defaults, output shapes, configuration, types, boundaries, and stated rejections. For each, record one of: implemented as designed, implemented differently, partly implemented, not implemented, or unknown. Keep this comparison in working context, not in a companion document.

Code establishes what is implemented, not what was verified or deployed. Do not infer a passed check from code alone, and do not run new verification beyond reading code and the command tree unless asked.

## Route each divergence

Classify every "implemented differently" or "not implemented" finding as minor or significant using the definition in the RFC conventions, then route it:

| RFC status | Minor | Significant |
| --- | --- | --- |
| `open` | Edit the affected RFC section in place. | Edit in place and flag it to the human as a design change that needs review in the PR. |
| `accepted` | Add one `> **Implementation note:**` line under the status block. | Do not edit the design. Report that a new RFC is needed, and offer `create-rfc` for it. |

If the implementation changes a pattern other code must follow, propose an update to the owning guide in `ARCHITECTURE.md`, `DESIGN.md`, `docs/architecture/`, or `docs/design/` as well. If the implementation contradicts an agreed product or security requirement, report the discrepancy and ask whether it is an intended design change or a defect; never redefine the requirement to match code.

Resolve open questions the implementation settles by editing the design sections of an `open` RFC and removing the answered question. Leave unimplemented scope in place.

## Set the status

Set the status the code supports, citing the evidence in your report:

- `accepted` only when every load-bearing decision is implemented, counting minor divergences recorded as implementation notes.
- `open` while any decision is partly or not implemented.
- `superseded` only when another RFC replaces this one; add `**Superseded by**:` with a link. A partial replacement is `**Amended by**:` and leaves the status unchanged.

## Review and hand off

Review the diff for lost requirements, unsupported completion claims, and broken links. Finish with the RFC location, the divergences found and how each was routed, the status and its evidence, and any decision the human must make, such as a new RFC or a guide change. If nothing diverges, report that instead of manufacturing edits.

Keep changes local unless publication is authorized. Commit/push, PR creation, implementation repairs, and messages to others are separate actions.
