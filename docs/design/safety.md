# Interaction and safety

Decide what the caller must supply before an operation can proceed. A person can confirm at a terminal. An unattended caller needs an explicit way to supply the same approval.

## Classify the effect

Classify the operation before choosing its prompt, defaults or preview. A read can consume substantial resources. A local write and a remote deletion need different interaction rules. Declare the effect and required inputs in help and command metadata so people and agents can choose the operation before running it.

| Effect | Interaction rule |
| --- | --- |
| Destructive provider operation, including single or bulk deletion | Confirm through the shared destructive-operation path. |
| Resource deletion | Keep the selector guard: named targets can be deleted directly; broader selectors require `--force`. No interactive confirmation prompt. |
| Resource-manifest push | Apply the manifest without prompting. Repeated pushes converge on the desired state. |
| Resource-manifest pull | Write the files without prompting. Callers manage local changes through their normal workflow. |
| Explicit configuration edit | Apply the requested edit without a confirmation prompt. Changing a destination can clear its bound credentials for every context sharing the entry. See [Literal edits and destination changes](../architecture/config-and-clients.md#literal-edits-and-destination-changes). |

Other writes need their own retry contract. See [how resource operations run](../../ARCHITECTURE.md#how-resource-operations-run).

### Guard expensive reads separately

A cost guard can refuse an expensive read before execution. Explain how to narrow the query and provide an explicit override for that invocation.

When a query exceeds a known budget or time range, the agent diagnostic should explain how to narrow the request and omit the bypass from its suggestions. When the estimate itself fails, suggest retrying or checking the datasource. In that case the diagnostic may explain the explicit override. The query guard accepts `--force` for one invocation and still checks cost when `GCX_AUTO_APPROVE` is enabled. See the [guard](../../internal/datasources/loki/guard.go) and its [recovery tests](../../internal/datasources/loki/guard_test.go).

## Choose required input, defaults and confirmation

Require enough input to identify the operation and its targets before a write. If an interaction has a safe default, use it where interaction is unavailable. If required intent is missing, fail with a diagnostic naming the argument, flag or other input that replaces the interaction.

Destructive provider commands use [ConfirmDestructive](../../internal/providers/confirm.go). Custom confirmation forms use its shared `CheckDestructiveBypass` check. Apply the checks in this order:

```text
--force supplied?       -> proceed
auto-approval enabled?  -> proceed
agent mode active?      -> refuse with required input
otherwise               -> ask [y/N]
```

The prompt goes to stderr and accepts affirmative input explicitly; a blank or negative answer declines. Use long-only `--force`, with no `-f` shorthand, for new provider commands. Do not introduce `--yes`, `--skip-confirmations` or another synonym. Keep released aliases working. For example, [resource deletion](../../cmd/gcx/resources/delete.go) has its own selector and alias rules.

Auto-approval does not enable `--include-managed`. The caller must pass that flag explicitly to include resources managed by external tools such as Terraform or GitSync.

The helper returns `(false, nil)` on a negative answer, so new command callers assign cancellation status themselves:

```go
proceed, err := providers.ConfirmDestructive(
    cmd.InOrStdin(), cmd.ErrOrStderr(), opts.Force,
    fmt.Sprintf("Delete %d resource(s)?", count))
if err != nil {
    return err
}
if !proceed {
    code := gcxerrors.ExitCancelled
    return &gcxerrors.DetailedError{
        Summary:  gcxerrors.SummaryOperationCancelled,
        ExitCode: &code,
    }
}
```

Keep a released command's decline behavior until an explicit compatibility change updates its output and status tests. [Errors](errors.md#map-the-outcome-to-an-exit-code) owns cancellation status.

## Run without a terminal

Treat three conditions separately: stdout being a pipe, input being unavailable, and agent mode being active. A redirected result does not authorize a write or guarantee there is nobody available to answer. Agent mode must never wait indefinitely for an interaction; it uses safe defaults or reports the required noninteractive input.

Closed stdin returns a confirmation error. `GCX_AUTO_APPROVE` uses `strconv.ParseBool`, with empty values skipped: `true` approves, `false` does not, and values such as `yes` fail parsing. This differs from `GCX_AGENT_MODE`, which accepts `yes` and `no`. Supported spellings belong to the [environment parser](../../internal/config/envparse.go); mode selection belongs to [output](output.md#select-a-format-for-this-invocation).

Trace the normal entry path before changing a gate. The helper short-circuits on `--force`, but an earlier CLI-option load can reject an invalid environment value before that check. A helper test alone cannot establish the command's behavior.

Preserve the operation's capability when replacing an interaction. A picker can accept the selected name as an argument; an editor can have a direct update operation. For example, `config use-context <name>` replaces context selection and `config set` replaces an interactive configuration edit. An explicitly configured noninteractive editor remains legitimate automation.

Expose noninteractive inputs in help and command metadata and test with stdin closed. Optional steps can take safe defaults. Approval prompts must be declined rather than silently accepted. Browser authorization, editors and wizards need an explicit unattended path instead of relying on agent detection to make the interaction work.

## Explain what a preview verifies

Document whether the operation supports a preview and what that preview does: local checks, remote validation or skipped unsupported work. A resource-layer flag does not promise preview support for every provider mutation.

`resources push` and `resources delete` expose `--dry-run`; `resources validate` always uses the dry-run path. The [client guard](../../internal/resources/remote/dryrun_guard.go) blocks mutating dry-run requests for resource types outside its [allowlist](../../internal/resources/remote/dryrun_allowlist.go), because some APIs ignore server dry-run and would apply the mutation. Keep supported resource types and request mechanics with that implementation.

When the guard skips a write, warn on stderr and record the skip reason `not server-verified`. For a guarded push, gcx checked that it could parse the manifest and that the API serves its kind. The spec still lacks server validation. For a guarded delete, gcx attempts a lookup and sends no delete. Both a found target and a NotFound response produce the same skip. Other lookup errors propagate. Skips alone keep exit 0, so a caller cannot infer target existence or server validation from that status.

Callers who know their deployment supports server dry-run for a resource can opt in with `--assume-server-dry-run <resource>.<group>` or per-context `resources.assume-server-dry-run`. Explain that assumption rather than presenting it as validation performed by gcx. Adapter and native write mechanics belong to the [resource guide](../architecture/resource-model.md); [errors](errors.md#represent-partial-results-and-mutation-summaries) owns counts, skip reasons and mutation outcome reporting.

## Cancel or retry safely

A new declined confirmation returns exit 5 and performs no write. EOF from the confirmation reader is an error explaining that interactive input is unavailable and naming `--force` as the explicit bypass. Do not turn EOF into approval or silently treat a refusal as successful execution.

Ctrl-C cancels the invocation context. Interrupted invocations exit 5 without an extra error rendering; preserve a command's already-emitted result and status, especially a partial mutation that saved work before cancellation. A second Ctrl-C can terminate stalled graceful shutdown. The [process boundary](../../cmd/gcx/main.go) and [signal tests](../../cmd/gcx/usageevent_process_test.go) own signal handling and inherited-disposition details.

Tell the caller what completed before recommending a retry. A saved identity, failed stage or partial batch summary is evidence of effects that already happened. Cancellation is not rollback. For a non-idempotent write, identify the saved result and explain how to resume without repeating its effects.
