---
name: fix-alert-quality
description: >-
  Brings Grafana alert rules into compliance with the org's alert rule quality
  policy (required annotations and labels). Use when the user asks to fix alert
  quality Findings or add missing annotations or labels the policy requires.
  Not for why an alert is firing (investigate-alert).
---

# Fix Alert Quality Findings

Bring alerting rules into compliance with the org's alert rule quality policy. The policy lists required annotations and labels. Each requirement is either enforced (a rule missing it is rejected on its next write) or detect-only (it only shows up as a Finding).

## Vocabulary

- **Finding**: one missing required annotation or label on one rule, named by a field such as `annotations.runbook_url` or `labels.team`. It is blocking when its requirement is enforced and detect-only otherwise.
- **Non-compliant rule**: an alerting rule with at least one Finding. Recording rules are never in scope. Paused rules are.
- **Fix**: a value for one missing annotation or label. A Fix only adds what the policy asks for. It never changes existing values or any other part of the rule.
- **Needs input**: a Finding with no confident Fix, because nothing could be inferred (a runbook URL, for example) or the evidence is split. It may carry a suggested value, which is written only after the user confirms it. A placeholder is never written.
- **Fix at source**: a Non-compliant rule managed by a tool outside Grafana (Terraform, kubectl, the classic provisioning API). Only its source can change it durably, so it is never fixed through Grafana.
- **Simplified routing**: the rule names its contact point directly (`spec.notificationSettings.receiver`), so its labels do not decide where notifications go. **Policy routing** is every other rule: labels are matched against a notification policy tree (the default tree, or the one named in `spec.notificationSettings.routingTree`).

## Prerequisites

gcx is installed and a context is configured (use the setup-gcx skill otherwise). Pass `--context <name>` when the target is known. If the user did not name a context and several exist, ask which one.

## Workflow

### 1. Read the policy and list all Findings

Read the policy so you know what is required and what is enforced. It is a singleton named `default`:

```bash
gcx resources get alert-rule-quality-policies/default -o json
```

If the kind is not found, find its name with `gcx resources list-types --no-schema -o json`. If the policy still cannot be read, say so and continue from the Findings, which carry their own enforced flag.

List every Non-compliant rule. Use `--all` so every page is read:

```bash
gcx alert quality list --all -o json
```

The response carries the compliance score, the totals, and the Non-compliant rules. Each rule has its rule UID, folder UID and title, group, title, `managerKind` and its Findings (kind, key, enforced). The command has one flag per filter, plus `--team`, `--limit` and `--all`; run `gcx alert quality list --help` for the exact names. Narrow with `--team <name>` only when the user asks to limit the work to one team. The compliance score always covers all rules, whatever the filters.

Read all pages before writing anything. Writing changes which rules are Non-compliant and shifts pages that are still being read. Keep the full result as the work list for the rest of the run. A non-zero exit or an error message means the check failed: stop and report it, and never treat it as full compliance.

### 2. Sort the work

Split the work list by `managerKind`:

- Empty `managerKind`: Grafana owns the rule. Continue to steps 3 to 5.
- Any other `managerKind` (Terraform, kubectl, the classic provisioning API, anything else): Fix at source. Go to step 6.

Within the first group, handle rules with a blocking Finding (enforced) first, since those reject the next write to the rule. Then the rules that only have detect-only Findings.

### 3. Infer values from sibling rules

Load the rules of each affected folder once (the folder UIDs come from the work list). The output is a list of rule groups with the rules under each group's `rules`. Flatten it before counting siblings. Each rule carries `labels`, `annotations`, `folderUid` and `type`. Pass `--limit 0` so the listing is not cut at 50 groups:

```bash
gcx alert rules list --folder <folder-uid> --limit 0 -o json
```

For each Finding, look at the other alerting rules in that folder (recording rules excluded), the siblings, and check which of them carry the missing key in `annotations` or `labels`:

- Rule-specific keys, whose correct value differs for every rule (for example a runbook URL, or a summary or description that names the rule's own symptom): always Needs input with no suggestion, whatever the siblings carry.
- For every other key, when every sibling that carries the key uses the same value, at least 3 siblings carry it, and they are at least half of all the siblings in the folder: that value is a confident Fix. This is typical for labels such as `team` or `severity`.
- For every other key, when at least one sibling carries the key but the previous bullet does not hold (siblings disagree, fewer than 3 carry it, or fewer than half do): Needs input. Offer the most common value as a suggestion.
- For every other key, when no sibling carries it: Needs input with no suggestion.

Never invent a value and never write a placeholder such as `TODO`, `changeme` or an example URL. A rule that stays Non-compliant is better than a rule with a made-up value.

### 4. Decide what is safe to write

A Finding is a confident Fix only when its value is inferred (step 3) and one of these holds:

- It is an annotation Finding. Annotations never affect routing.
- It is a label Finding on a rule with Simplified routing.

For a label Finding on a Policy routing rule, read the rule's notification settings first (`gcx resources get alertrules/<rule-uid> -o json`, field `spec.notificationSettings`). Adding or changing a label there can change which notification policy matches and so where notifications go. Do not write the label unless the user confirms. To help them decide, read the tree that applies and say which routes the new label would match:

```bash
gcx alert notification-policies get -o json
gcx alert routing-trees get <tree-name> -o json
```

Use the first for rules without a named tree and the second for rules with `spec.notificationSettings.routingTree`. Record the label Finding as Needs input, with the proposed value and the routing effect, and ask the user once for the whole batch.

### 5. Write the Fixes

Collect all confident Fixes for one rule into a single write. Pull the rules, edit only `spec.annotations` and `spec.labels`, and push them back:

```bash
gcx resources pull alertrules/<rule-uid>,<rule-uid> -p ./alert-quality-fix
# edit the pulled files: add only the missing keys, change nothing else
gcx resources push alertrules -p ./alert-quality-fix --omit-manager-fields
```

Rules:

- Add only the keys named by Findings. Leave existing values, the query, the schedule, the notification settings and every other field untouched.
- Always pass `--omit-manager-fields` so the push does not stamp the rule as managed by gcx. Without it the rule would show up as code-managed in the next listing.
- Do not pass `--include-managed`. Rules managed by other tools are Fix at source.
- Alert rules are not on gcx's server dry-run allowlist, so `--dry-run` sends no change and reports them as skipped. It still confirms the pulled file parses and the kind is served, but it does not validate the spec, so check the pulled files yourself before pushing.
- Remove the pulled directory when the run is over.

When the user confirms a Needs input value, write it the same way.

### 6. Fix at source

For each rule with a `managerKind`, find where its source lives:

- The repository is in the workspace (Terraform files, kubectl manifests, provisioning files): search it for the rule by title and group, and edit the source. Add only the missing annotations and labels, using the same inference and Needs input rules as above (a Fix at source rule can also carry Needs input values). Do not run `terraform apply`, `kubectl apply` or any deploy step, and do not push or commit unless the user asks. The user's pipeline applies the change, and an edit in Grafana would be overwritten by it.
- The repository is not in the workspace: write nothing and list the rules for the user, with folder, group, title, `managerKind` and the missing fields.

### 7. Re-check and summarise

Run the listing again and compare it with the work list:

```bash
gcx alert quality list --all -o json
```

Report three groups:

- **Fixed**: rules that are no longer Non-compliant, with the keys added.
- **Needs input**: each Finding waiting on the user, with the suggested value if there is one and the reason (rule-specific key, nothing to infer, siblings disagree, too few siblings carry the key, or a label on a Policy routing rule).
- **Fix at source**: each code-managed rule with its `managerKind` and missing fields, and whether the source was edited in the workspace or only listed.

End with the compliance score from the re-check. A rule that is still Non-compliant and belongs to none of the groups is a defect in the run: say so and investigate it.
