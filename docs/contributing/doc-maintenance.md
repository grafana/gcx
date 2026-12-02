# Documentation maintenance

Update documentation when a change affects what readers need to know. Explain behavior, architecture boundaries, contracts, and tradeoffs; use the source tree for package, file, command, and dependency inventories.

## Where documentation lives

- `docs/sources/` — public documentation for people using gcx, published to the Grafana website by `mise run docs`.
- `docs/contributing/` — contributor process and reference guides (not part of the website build).
- `docs/architecture/` and `docs/design/` — the mechanics behind the rules in `ARCHITECTURE.md` and `DESIGN.md`.
- `.agents/skills/` — procedural agent workflows (interviews, step order, verification loops, review reports). Skills link to `#anchors` in `docs/` rather than restating contracts.
- `docs/reference/` — retiring. Do not add documents there; user-facing files move to `docs/sources/` and contributor files move to `docs/contributing/`.

## What belongs in a doc (the three-part test)

Before adding or keeping a statement in architecture, design, or contributor docs, check three gates in order:

1. **Is this the rule we want?** Docs codify the target, not today's violations. Keep the desired rule and track existing code violations in an issue or test allowlist; never name violators in rule text. If it is not a rule we want, delete it.
2. **Could a competent agent with repo access and a built binary reconstruct it in under a minute?** If yes, delete it and point to the source file or command instead.
3. **Who gets it wrong and what breaks?** If there is no clear answer, it is decoration; delete it.

Architecture docs describe **patterns and anything that guides an implementation decision**, not individual providers. A provider gets a markdown doc only for a commitment the code cannot make (a deprecation window, API tier requirement, auth peculiarity, or known gap).

## What to update

- **User-visible behavior:** update the relevant guide in `docs/sources/`. `README.md` is the product tour: update it when behavior it shows changes.
- **Architecture or shared contracts:** update the owning file in `docs/architecture/` or `docs/design/`, and `ARCHITECTURE.md` or `DESIGN.md` when top-level boundaries or rules change. Adding a provider or datasource kind through an existing contract normally needs no core architecture edit.
- **Contributor workflows:** update `CONTRIBUTING.md`, `AGENTS.md`, or the affected skill in `.agents/skills/`. `CLAUDE.md` is a symlink to `AGENTS.md`.
- **Design proposals:** follow [RFC conventions](../rfcs/README.md): name new RFCs `YYYY-MM-DD-<slug>.md` with status `open`, set `accepted` in the PR that completes the implementation, route later divergence by the minor/significant amendment rules (implementation note vs new RFC), and update the owning architecture or design guide when a shared pattern changes.

## Style for humans and agents

`ARCHITECTURE.md` and `DESIGN.md` state each binding rule and its consequence (what you must do and what breaks otherwise). The guides below them hold the mechanics. Neither restates the other's half.

- **Lead with the decision table or bulleted rule list**, then show one minimal example, then link to the owning code or test.
- **Keep paragraphs short (2–4 sentences)** and put one invariant per bullet so both humans and agents can scan without missing edge cases.
- **Keep headings short and stable** — contributor skills link directly to `#anchors`.
- **Put the verification command beside the rule** when a local test or CLI command enforces it.
- **Give each rule one home.** A pointer is a link plus at most one sentence explaining why to follow it; never copy the rule body into another doc or skill.
- **Avoid volatile counts, dependency versions, timestamps, and hand-maintained inventories.**

When moving or deleting a document, repair incoming links across docs, `.agents/skills/`, Go comments, and repository configuration. Keep restricted research outside this public checkout.

## Verification

Check changed examples and links against source and run `mise run docs` to validate `docs/sources/`. Check contributor-document links separately.

Do not regenerate `docs/sources/cli-reference.md` in command PRs. `mise run tag` refreshes the released reference during releases; use `mise run docs:refresh` for standalone updates. Test generator changes with `go test ./scripts/...`.
