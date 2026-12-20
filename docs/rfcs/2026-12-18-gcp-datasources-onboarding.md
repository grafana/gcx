# GCP datasources onboarding

**Status**: open

## Summary

`gcx datasources onboard gcp` turns a person's gcloud sign-in into healthy Grafana Google Cloud Monitoring and BigQuery datasources backed by least-privilege service accounts. It discovers the resource tree first, asks for the smallest grant that works, writes the result as a plan file, and changes nothing until the person agrees. An existing service account key skips the guided part and joins the flow at verification.

## Motivation

Connecting Grafana to Google Cloud takes several steps across two products: enable APIs, create a service account, grant roles at the right scope, create a key, then configure and test each datasource. Each step fails in its own way (a missing right, a disabled API, an organization policy that blocks keys), and the errors rarely say what to run next.

Enterprise Google Cloud estates make this harder. Projects sit directly under an organization or inside nested folders, access is granted at any node and inherited downward, and one Grafana stack often needs to read several projects owned by different teams. A new service account holds no roles and cannot list projects, so the usual "create the account, then look around" order cannot work. People end up granting broad roles at a high node because narrowing needs information they do not have.

## Scope

Goals:

- One command takes a signed-in person from nothing to healthy datasources, or to a plan an administrator can apply.
- Discovery runs as the person, so the design of the accounts and grants is informed by the real resource tree.
- Grants default to the lowest node that covers each group of projects, and the plan shows how many projects each grant reaches.
- Every failure becomes a next step with the command that fixes it.
- Re-running the command repairs state rather than duplicating it.

Exclusions:

- Authentication without a downloaded key (impersonation, workload identity federation) is a possible follow-up; see unresolved questions.
- Other clouds. The shape (discover, design, plan, apply, verify) is meant to carry over, but this RFC covers Google Cloud only.
- Managing the lifecycle of keys after onboarding, such as rotation.

## Milestone 1

The first milestone is deliberately simpler than the full design below. It is the first version released for feedback.

- **Discover everything.** Discovery lists every project the signed-in person can see, with no folder or project filter.
- **No grouping.** Each discovered project is one resource. gcx creates one service account and one datasource per resource, instead of grouping projects under shared accounts and folder grants. Grants are made on the resource itself.
- **Plan, then gate.** gcx prints the plan before changing anything. For each datasource it says which project is billed for Cloud Monitoring API calls. An agent gate, placed between the plan and the first change, stops an agent from applying without explicit confirmation.
- **Direct API.** gcx creates the datasources through the Grafana API. It does not write manifest files.
- **Same syntax.** The command matches the existing `gcx datasources onboard` syntax and health-checks each datasource it creates.

Account design (grouping, lowest grant node, reach) and the plan file for administrator handoff come after this milestone. The plan model keeps the fields for them, so milestone 1 does not block them. The feature lives in gcx core (decided 2026-12-18). The onboarding logic still stays in packages with no dependency on the command layer, so it stays testable and could be moved later.

## User experience

Guided path, no key file:

```
gcx datasources onboard gcp
```

gcx checks gcloud and the active account, lists the projects the person can see, tests whether they may create accounts, set IAM policy and create keys, and proposes a plan: which accounts to create, which roles on which node, and which datasources will result. The person reviews it and confirms. gcx then enables the APIs, creates each account with no roles, grants the roles, creates a key and hands it to Grafana, verifies what each key can reach, and creates or updates the datasources.

```
gcx datasources onboard gcp --dry-run      # stop after the plan
gcx datasources onboard gcp --force        # skip the confirmation
gcx datasources onboard gcp --key-file K   # bring your own key
```

Without a terminal, gcx prints the plan, changes nothing and reports that no confirmation is available. If a needed right is missing, gcx writes the plan and prints the commands an administrator must run. Bring your own key is for CI and for accounts an administrator prepared: gcx verifies what the key reaches, compares it with the plan if there is one, and continues from there.

The command finishes with a next-steps report. An empty report means onboarding is done.

## Technical design

### Stages

| Stage | Acts as | What it does | Stops when |
| --- | --- | --- | --- |
| Sign in and verify | The person | Checks gcloud, the active account and the default project | gcloud is missing or no account is signed in |
| Preflight | The person | Tests the rights to create accounts, set IAM at the planned scope and create keys, and whether an organization policy blocks keys | A right is missing: prints the commands for an administrator |
| Discover | The person | Lists folders and projects, which of the Monitoring and BigQuery APIs are on, and existing Grafana datasources | Nothing usable is found |
| Design | The person | Groups projects into accounts and picks the lowest grant node for each | Never |
| Review the plan | The person | Writes the plan file and asks for agreement | A dry run, or the person declines |
| Apply | The person | Enables APIs, creates each account with no roles, grants roles, creates a key | A step fails |
| Verify | The account | Checks what each key reaches against the plan | No supported service is usable: nothing is created |
| Create or update | The account | One datasource per service per account, then a health check | Never |
| Report | Neither | Prints next steps with commands | Never |

### Identity

Everything up to Apply acts as the signed-in person through gcloud. Only after the key exists does gcx act as the service account. This split is the reason discovery comes before account creation.

### Account design

One account is the default. More are added when the audience or the risk differs.

| Situation | Accounts | Grant scope |
| --- | --- | --- |
| One team, a few projects | 1 | Each project |
| Many projects under one folder, one audience | 1 | The folder |
| Production and development with different audiences | 1 per environment | The environment's folder |
| A project holding sensitive data | Its own account | That project only |
| Several accounts sharing one default project | 1 per audience | Per account |

Roles: the Monitoring viewer role and the BigQuery data viewer role on each covered project, the BigQuery job user role on the default project where queries run and are billed, and optionally the Browser role so projects can be searched. The role needed to grant on a folder or organization is to be confirmed.

### Plan file

The plan lists accounts, roles, scopes, the projects each grant reaches, and the datasources that will be created or updated. It is the output of a dry run, the handoff to an administrator, and the input to tests. It contains no credentials.

### Datasource matching

A datasource is matched by type and account email. A datasource created by gcx is updated. One created by anything else is skipped and listed in next steps, and `--adopt` updates it and replaces its credentials. Because matching uses the account, several accounts can share a default project and each gets its own datasources.

### Credentials

The key is created after the grants and handed to Grafana as the datasource credential. It is written to disk only when the person asks, with owner-only permissions. A key creation blocked by organization policy is detected in preflight, before anything is created.

### Failure behavior

Preflight stops before the first change. Apply steps are idempotent, so a failed step leaves state a re-run repairs. A failing service during verification gets a next step; if no service works, nothing is created.

## Implementation plan

Each phase ships on its own, with tests, behind an experimental `datasources onboard gcp` command as the [command naming guide](../design/command-naming.md#mark-experimental-commands-before-release) requires. Phases 1 to 5 deliver milestone 1; phase 6 and later are the fuller design. A first happy path through phases 1 to 5 exists: it discovers every visible project, prints the plan, checks rights, asks for confirmation and applies it, creating one account and a Monitoring and a BigQuery datasource per project. It needs hardening before release: more failure handling, tests against real projects, and the validation listed under unresolved questions.

1. **Plan model and preflight.** Done in the first slice: the plan type, the gcloud runner seam, the rights checks and the administrator commands. The command, plan printing, `--dry-run` and the billing-project line for each datasource are in place.
2. **Discovery of everything.** List every project the person can see through the Resource Manager API, which APIs are enabled in each, and existing Grafana datasources. No filtering. The real `PermissionTester` lands here.
3. **One account per resource.** Build one plan entry per project: a service account in that project with its roles granted on that project, and one datasource per usable service. Print the count of accounts and datasources the plan will create.
4. **Apply and agent gate.** Idempotent steps through the Google Cloud APIs: enable APIs, create the account, grant roles, create a key. The agent gate sits between the printed plan and the first change. Without confirmation, gcx prints the plan, changes nothing and exits 5; in agent mode it refuses and names `--force`.
5. **Verify and datasources.** Per-key reach check, matching by type and account email, create or update through the Grafana API, health check, and the next-steps report.
6. **Grouping.** Group projects into shared accounts, choose the lowest grant node, show each grant's reach, and add `--key-file` for bring your own key.
7. **Hardening.** Agent annotations, token-cost hints, help text, examples and the user guide (`docs/sources/guides/onboard-cloud-datasources.md`) are done. Requests that Google Cloud rate limits (HTTP 429) are retried a bounded number of times, and reads are also retried after a gateway or availability error; writes are not, so a key creation is never repeated. Granting a role is retried when the policy changed between reading and writing it (HTTP 409), so concurrent changes do not fail a project. Revoking a key that no datasource uses still works after an interrupt, so a cancelled run leaves no orphaned key. Tests run the whole flow against a fake Google Cloud server and a fake Grafana, including discovery failures that must change nothing. Still to do: validation against real projects.

## Decisions and additions

- **Core.** The feature lives in gcx core, not in a skill or extension.
- **Approval gate.** The gate between the printed plan and the first change is a shared `flow.Gate`. It follows the safety guide's destructive-operation rules (`--force` or `GCX_AUTO_APPROVE` proceed, agent mode without them is refused, otherwise a `[y/N]` prompt) and returns an `Approval` that the apply code requires, including immediately before a service account key or client secret is created, so credentials cannot be created without a confirmation. In agent mode gcx never prompts: it applies only with `--force` or auto-approval. A declined plan exits 5, a failed preflight exits 3, and a partial failure exits 4 after the result is written.
- **Second confirmation for large plans.** A plan that creates more accounts than `--max-accounts` (default 10, an arbitrary starting point) needs the exact account count, typed by a person or given as `--confirm-count`. `--max-accounts` must be at least 1 and, without a terminal, cannot be raised above the default. `--confirm-count` is an acknowledgement by number, not a barrier against someone who controls the command line.
- **Azure.** `gcx datasources onboard azure` follows the same stages with one app registration and one Azure Monitor datasource per subscription. The role is Monitoring Reader on each resource group by default; a role on a whole subscription is valid only with the explicit `--subscription-scope` opt-in, which the plan records and prints a warning for. Credentials are client secrets that expire after 180 days; rotation is not managed.
- **Shared code.** Runner, preflight report, approval gate, redaction, rollback stack and Grafana datasource types live in `internal/datasources/onboard/flow` and are used by both clouds.
- **Conformance with DESIGN.md and ARCHITECTURE.md.** Confirmation uses `--force` (never `--yes`) and the shared bypass rules; a declined plan exits 5, a failed preflight 3, a partial failure 4. HTTP goes through `httputils` with retries off for these writes. Known deviations: the command paths `datasources onboard gcp` and `datasources onboard azure` end in a cloud name, not a canonical verb, so they are listed in `non_canonical_command_operations.json`; the confirmation is a custom prompt rather than `ConfirmDestructive` because it adds the large-plan count (it reuses `CheckDestructiveBypass` and `Prompt`).
- **Deferred.** `--key-file` (bring your own key) and grouping projects under shared accounts remain phase 6, after milestone 1.
- **Still open.** Keyless authentication (impersonation or workload identity federation); checking the datasource settings for both clouds against running Grafana and live tenants.

## Drawbacks

- The guided path is longer than a script that creates one account and one key, and needs the person to hold broad enough rights to discover.
- The plan file adds a format to maintain and keep stable.
- A downloaded key remains a long-lived credential until a keyless path exists.
- Azure client secrets expire after 180 days and gcx does not rotate them. An expired secret makes the datasource fail authentication (`AADSTS7000222`) until the person replaces it. gcx reports the expiry date at creation; re-running onboarding leaves an existing datasource unchanged, so replacing the secret is manual (new secret in Azure and Grafana, or delete and recreate). Rotation and expiry reports remain future work.

## Rationale and alternatives

- **Discover as the person.** The alternative is to create the account first and discover as it. A new account has no roles and cannot see the tree, so the grant design would be blind.
- **One account by default.** More accounts isolate access but multiply credentials and datasources. The default keeps the common case simple and splits only on evidence of different audiences.
- **Plan as a file.** Printing a plan is simpler, but a file can be handed to an administrator and checked in tests.
- **Match by account email.** Matching by default project forces one account per project or an overwrite. The account is the identity that actually differs.

## Prior art

- Terraform's plan-then-apply flow: a reviewable plan before change.
- Idempotent provisioning tools: a re-run repairs state instead of duplicating it.

## Unresolved questions

Design decisions:

- In milestone 1, is a resource a project? This RFC reads "one account per resource" as one per project.
- Can Grafana's Google Cloud datasources authenticate without a long-lived key, and should gcx prefer that where available? Resolve by checking the datasource authentication options.
- May the person also ask for an owner-only copy of the key on disk?
- Who may apply a plan an administrator received, and should the plan record who wrote it and when?
- At what number of projects should a grant move from a project list to a folder?
- With one account per project in milestone 1, what does `--key-file` do? A supplied key belongs to one account that may reach many projects, so it is unclear whether it replaces discovery, which projects and datasources it maps to, and how it is compared with a plan. Phase 6 should not add the flag until this is decided.
- What grouping rule turns discovered projects into shared accounts (folder, label, name pattern, or an explicit choice by the person)? Phase 6 depends on this.

Technical validation:

- The Grafana datasource settings used for JSON key authentication for Cloud Monitoring (`stackdriver`) and BigQuery (`grafana-bigquery-datasource`): `authenticationType: jwt`, `clientEmail`, `tokenUri`, `defaultProject` in `jsonData`, and `privateKey` in `secureJsonData`. Checked against the BigQuery plugin's settings model and schema (`pkg/bigquery/types`, `pkg/schema/settings.gen.json`) and the Cloud Monitoring provisioning documentation in grafana/grafana. Still not checked against a running Grafana.
- Re-running creates a new key only for projects whose datasources are missing; confirm that this is the right rule for a project whose key was revoked.
- The exact IAM role required to grant on a folder or organization.
- The nesting limit for folders and the limits on projects per grant, from the Google Cloud documentation.

## Future possibilities

- Keyless authentication through impersonation or workload identity federation.
- Key rotation and expiry reports.
- The same discover, design, plan, apply and verify shape for other clouds.

## Terminology

- **Default project**: the project where BigQuery jobs run and are billed.
- **Grant scope**: the project, folder or organization on which a role is granted.
- **Plan**: the file describing accounts, grants and datasources before anything changes.
- **Reach**: the set of projects an account can read through its grants.
