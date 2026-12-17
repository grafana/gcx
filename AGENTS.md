# gcx — Agent & Developer Entry Point

> Lightweight map for autonomous coding agents. Read this first, then navigate to specific docs on demand.

## Quick Start

**gcx** is a Go CLI framework for Grafana. Core and provider commands share configuration, transport, and output conventions. Providers can also expose typed resources to the generic manifest pipeline. Datasource kinds have a separate query extension contract.

Build and test commands live in [CONTRIBUTING.md § Development environment](CONTRIBUTING.md#development-environment) (`mise run gate` for fast local checks without Docker; `mise run all` for the full pre-PR gate including Docker and docs). Test tasks and the release-reference generator pin `GCX_AGENT_MODE=false` automatically.

## Documentation Map

| Task or topic | Read first | Deep dive |
| --- | --- | --- |
| **Product fit** | [VISION.md](VISION.md) | — |
| **Architecture & rules** | [ARCHITECTURE.md](ARCHITECTURE.md) | [extensions](docs/architecture/extensions.md), [resource-model](docs/architecture/resource-model.md), [config-and-clients](docs/architecture/config-and-clients.md) |
| **CLI & agent UX rules** | [DESIGN.md](DESIGN.md) | [command-naming](docs/design/command-naming.md), [safety](docs/design/safety.md), [output](docs/design/output.md), [errors](docs/design/errors.md) |
| **Contribution workflow & code conventions** | [CONTRIBUTING.md](CONTRIBUTING.md) | [doc-maintenance](docs/contributing/doc-maintenance.md), [grafana-cloud-api-tiers](docs/contributing/grafana-cloud-api-tiers.md), [provider-discovery-guide](docs/contributing/provider-discovery-guide.md) |
| **Adding a provider or capability** | [`contribute`](.agents/skills/contribute/SKILL.md) | [extensions](docs/architecture/extensions.md), [command-naming](docs/design/command-naming.md) |
| **Adding a signal or datasource query** | [ARCHITECTURE.md § Datasource extensions](ARCHITECTURE.md#datasource-extensions-and-queries) | [extensions](docs/architecture/extensions.md#datasource-kinds-and-query-command-mounting), [`datasource-implementation`](.agents/skills/contribute/references/datasource-implementation.md) |
| **Creating, reviewing, or updating an RFC** | [docs/rfcs/README.md](docs/rfcs/README.md) | [`create-rfc`](.agents/skills/create-rfc/SKILL.md), [`review-rfc`](.agents/skills/review-rfc/SKILL.md), [`update-rfc`](.agents/skills/update-rfc/SKILL.md) |
| **Reviewing someone else's PR** | [REVIEW.md](REVIEW.md) | [`review-pr`](.agents/skills/review-pr/SKILL.md), [Compliance Hierarchy](#compliance-hierarchy) |
| **Releasing a version** | [`release`](.agents/skills/release/SKILL.md) | [CONTRIBUTING.md § Releasing](CONTRIBUTING.md#releasing-gcx) |
| **Public user docs & product tour** | [README.md](README.md) | [docs/sources/](docs/sources/) |

Use `bin/gcx help-tree` for the current command surface, `cmd/gcx/` for command wiring, and `internal/` for implementation.

## Compliance Hierarchy

Check work against these documents in order during planning, implementation, and pre-flight:

| # | Doc | Strictness | What to check | If violated |
| --- | --- | --- | --- | --- |
| 1 | [VISION.md](VISION.md) | **Product fit** — wasted work | Does this belong in gcx? Does it serve the core beliefs? | Pause; confirm direction with a human. |
| 2 | [ARCHITECTURE.md § Rules](ARCHITECTURE.md#rules) and [DESIGN.md](DESIGN.md) | **Rules** — bug | Layering, pipeline, provider registration, transport, command grammar, output contract, exit codes, safety | Fix. Existing violations are tracked debt, not precedent. Waivers need maintainer approval in the PR. |
| 3 | [CONTRIBUTING.md § Rules and code conventions](CONTRIBUTING.md#rules-and-code-conventions) | **Code conventions** — review defect | Options pattern, tests, dependencies, linter suppressions, commit titles | Fix. |
| 4 | [docs/design/](docs/design/) | **Design mechanics** — UX defect | Command naming and discovery, safety, output protocols, errors | Fix. New code must comply. |
| 5 | [docs/architecture/](docs/architecture/) | **Architecture mechanics** | Extensions, resource model, configuration and clients | Prefer compliance; document deviations in the PR or an RFC. |

## Agent-Specific Conventions

The project's architecture, design, and Go conventions live in the documents above. These rules apply specifically to agent skills and workflows:

- **Skill placement follows the audience.** Portable user workflows live in `claude-plugin/skills/` (embedded in the binary); repo-only contributor workflows live in `.agents/skills/`.
- **`.claude/skills` is a Git-tracked relative symlink to `../.agents/skills`.** Edit files in `.agents/skills/`; never replace the symlink with a copy. `mise run validate-skills` checks the link and front matter.
- **Skills only reference commands and flags that exist.** CI validates every `gcx` invocation in both skill trees against the real command tree.
- **The bundled skill set is frozen.** `internal/skills/testdata/bundled_skill_allowlist.txt` only shrinks; new skills go to [grafana/skills](https://github.com/grafana/skills); edits and removals are fine (see [CONTRIBUTING.md § Agent skills](CONTRIBUTING.md#agent-skills)).
- **Bundled skills are registered for their whole lifecycle.** Register each in `claude-plugin/skills-catalog.yaml` and append to `internal/skills/testdata/shipped_skills.txt`. Never delete a retired name from either file (see [skill lifecycle](claude-plugin/README.md#skill-lifecycle)).

## Mandatory Checklists

### Before every commit

1. `gofmt -w <touched-go-files>`
2. `mise run lint` and `go test ./...`
3. Leave `docs/sources/cli-reference.md` untouched in command PRs (`mise run tag` refreshes it on release; test generator changes with `go test ./scripts/...`).
4. `mise run docs` (Docker required) and `git status` (no unstaged surprises).

### Before opening or updating a PR

1. **Compliance check** across all 5 levels of the [Compliance Hierarchy](#compliance-hierarchy).
2. **Sync with base:** `git fetch origin main && git rebase origin/main`.
3. **Full gate:** `mise run all` (subsumes the pre-commit checks; requires Docker).
4. **Docs gate:** follow [doc-maintenance.md](docs/contributing/doc-maintenance.md).
5. **PR body & title:** use [Conventional Commits](CONTRIBUTING.md#rules-and-code-conventions) and the [PR template](.github/pull_request_template.md) (`### What`, `### Why`, `### How to test`, `### Reviewer notes` in that order, every section filled in).
6. **Push:** `git push` and verify `git status` shows up to date with origin.

## GitHub Issues & Security

Always anonymize system-specific details in GitHub issues, comments, and snippets (`<my-context>`, `<stack>`, `https://example-<region>.grafana.net`, `12345`, `grafanacloud-<stack>-prom`; never include tokens or credentials).

Report security vulnerabilities privately via [Grafana's security reporting page](https://grafana.com/legal/report-a-security-issue/), never as public GitHub issues.
