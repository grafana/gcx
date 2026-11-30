# Configuration and execution context

This guide follows configuration from stored files to the runtime view a command consumes. [Client and API communication](client-api-layer.md) continues from that view to authenticated requests. The [configuration reference](../sources/configuration.md) owns the field reference and setup examples.

## Stored model and references

Use kebab-case for YAML field names and uppercase snake case for environment variables. Provider environment overrides normalize underscores in the key to hyphens. See the [configuration reference](../sources/configuration.md#configuration-reference).

A version-1 file separates connection ownership from context selection. A stack entry owns its Grafana destination and credential together. A Cloud entry owns its Cloud API destination and credential together. Contexts contain references and datasource defaults, so several contexts can share either entry. Using different Grafana identities for one server requires separate stack entries in this format.

```yaml
version: 1
current-context: operations
stacks:
  primary:
    grafana:
      server: https://grafana.example.com
      org-id: 1
cloud:
  organization:
    api-url: https://grafana.com
contexts:
  operations:
    stack: primary
    cloud: organization
    datasources:
      prometheus: operations-metrics
  reporting:
    stack: primary
    cloud: organization
    datasources:
      prometheus: reporting-metrics
```

The example omits credentials. Both contexts share a connection but choose different default datasources. A literal edit to `stacks.primary` affects both; a process-local override for `operations` affects only that invocation.

[`Config.Resolve`](../../internal/config/types.go) wires each context's runtime Grafana, provider, stack, and Cloud views from its named references after decode, merge, or mutation. Stack pointers initially share the stored entry. Dangling references remain unresolved and are reported by validation. Global resource settings are union-merged with the selected stack's settings.

## Source layers and merge boundaries

[`LoadLayered`](../../internal/config/loader.go) has two source-selection modes. `--config` selects exactly one file; otherwise `GCX_CONFIG` can select exactly one file. Both bypass discovery. With neither set, existing sources load from lowest to highest priority:

| Layer | Discovery |
| --- | --- |
| System | Platform system configuration directory, including `XDG_CONFIG_DIRS` |
| User | `$HOME/.config/gcx/config.yaml`, then the platform XDG location; first existing user file wins |
| Repository | `.gcx.yaml` in the current working directory |

With no discovered file, the standard user location is initialized with a `default` context. Explicitly declared versions other than `1` fail before migration, backups, or credential-store access.

[`MergeConfigs`](../../internal/config/merge.go) uses different boundaries:

| Section | Higher-priority behavior | Reason |
| --- | --- | --- |
| Named `stacks` and `cloud` entries | Replace the whole entry | A destination cannot inherit another source's credential |
| Named `contexts` | Merge fields | References select complete entries; datasource defaults can vary independently |
| Global `resources` and `diagnostics` | Merge fields | Individual global settings can be overlaid |

For example, a local `stacks.primary` containing only a different server replaces the complete user entry. It cannot borrow the user entry's token. This atomic boundary is required for credential-bearing entries; field-level merging would combine trust from unrelated sources.

### Credential-store policy

`credentials.keychain` is trusted storage policy, resolved once per invocation before opening a store. It accepts `on` or `off`, defaults to `on`, and follows these priorities:

```text
Explicit file: GCX_KEYCHAIN -> selected file -> default on
Discovery:     GCX_KEYCHAIN -> user -> system -> default on
```

An automatically discovered repository file cannot change this policy; its value is ignored with a warning. Explicit selection authorizes that file for the invocation. Invalid environment values warn and resolve to `on`; invalid trusted file values fail validation. The selected policy travels with later raw-owner reloads and OAuth persistence, so those reloads cannot change it.

### Source snapshots and recovery

Loads capture source identities and revisions. The ordinary layered read is optimistic: a detected concurrent write triggers one fresh discovery and load under canonical source writer locks, acquired once in sorted order. Locks are released before command overrides. Other errors return directly; source changes during recovery also fail. External editors do not obey these locks, so revision checks still apply. Source discovery and later lazy secret resolution do not form one atomic transaction.

## Context selection and runtime overrides

The CLI chooses a context before applying environment overrides:

```text
--context -> GCX_CONTEXT -> current-context -> default
```

Unknown explicit names fail. `GCX_CONTEXT` is interpreted by the CLI and passed as a loader override; the layered loader does not read it itself. `config use-context` changes the stored selection. `GetCurrentContext` can return nil, so callers must check before consuming it.

A normal strict command follows this chain:

```text
config command options
  -> LoadLayered: select sources, decode, bind identities, merge, resolve refs
  -> context-selection override
  -> ParseEnvIntoContext(selected context)
  -> selected-context validation and credential-binding checks
  -> resolved Context
  -> ToRESTConfig and token-persistence wiring (client guide)
```

Secret references for non-current contexts resolve lazily via `Config.ResolveContext`, including a context selected by an override. [`ParseEnvIntoContext`](../../internal/config/envparse.go) detaches the selected stack's Grafana/TLS/provider/resource view before applying process-local `GRAFANA_*` values. Cloud auth overrides create an ephemeral Cloud entry. Persisted owner identity and credential-rejection evidence survive detachment, but changes cannot reach sibling contexts or `Config.Stacks`. Write paths reload the raw destination rather than serializing this overridden runtime view.

Blank or whitespace-only credential environment values do not replace stored credentials, including provider keys declared secret. Other fields retain ordinary override semantics. A nonblank `GRAFANA_TOKEN` selects token auth for this invocation; `GRAFANA_PASSWORD` alone does not select Basic auth. See [destination and credential selection](client-api-layer.md#destination-and-credential-selection) and the [environment reference](../sources/cli-reference.md#environment-variables).

### Repository trust boundary

Fresh credentials from flags, prompts, environment, or OAuth cannot be combined with a destination from an automatically discovered repository file. This includes proxy and TLS identity settings, not just the server URL. Rejected credentials remain evidence of configured authentication and cause a pre-network error; consumers must not fall back to anonymous requests. Explicit `--config` or `GCX_CONFIG` selection authorizes that source. Existing plaintext or correctly bound keychain credentials can be reused only for their unchanged destination. File-backed client certificates are external credentials and require the same explicit source authorization.

Direct-provider loaders additionally pair endpoint environment changes with a fresh corresponding credential environment override. They resolve endpoint, Grafana auth, Cloud auth, and stack metadata from one loaded snapshot. Generic resource operations carry their immutable explicit config selection through lazy adapter reads, mutations, refresh, and cache writes. Implicit provider write-back skips automatically discovered repository files.

Strict loads validate resolved references, server, selected authentication material, rejection evidence, and usable namespace identity. Tolerant inspection and raw-target mutation loads permit repair of incomplete contexts. `config check` checks all contexts unless explicitly scoped. A missing optional Cloud binding is valid; a dangling binding is an error, and operations needing Cloud auth report their own recovery hint. `ValidationError` carries a YAML path for source annotation when the value came from the file.

## Mutation, persistence, and secret handling

[`LoadForWrite`](../../internal/config/loader.go) loads a selected raw layer; mutations must not flatten merged configuration into it. Login has a narrower [owner-selection and revision guard](client-api-layer.md#login-owner-and-destination-guards) for its known mutation intent. Domain persistence rules live in `internal/config` so config editing, login, and refresh use the same protections.

### Literal edits and destination changes

[`SetValue` and `UnsetValue`](../../internal/config/editor.go) traverse literal, dot-separated YAML names after [`ValidateConfigPath`](../../internal/config/path.go). They do not implicitly follow a context reference. For example:

```text
contexts.operations.stack             -> binding in this context
stacks.primary.grafana.server          -> shared stack connection
cloud.organization.api-url             -> shared Cloud destination
```

Traversal allocates pointers and map entries as needed; unset clears a leaf or removes a map entry. Map keys containing `.` require the editor command because the path grammar cannot represent them. Initialization of a missing explicit file requires the loader's absent-source revision evidence and a write that cannot replace a newly appeared file.

Destination edits clear affected credentials: changing the Grafana server or OAuth proxy clears Grafana auth, changing a direct-provider endpoint clears its bound credential, and changing a Cloud API/OAuth origin clears its credential. Normalization-equivalent edits preserve them. Literal edits affect every context sharing an entry. Login instead isolates a changed shared Cloud entry by copying it and rebinding the initiating context.

Adding a config field starts in `types.go` with matching YAML/JSON names, an optional environment tag, and `datapolicy:"secret"` when appropriate. The editor and redactor use reflection; add field validation and transport mapping where needed. Provider config keys use their registered `ConfigKey` declarations.

### Source-bound secrets

[`keychain.go`](../../internal/config/keychain.go) binds each tracked secret to:

```text
canonical source + owner kind/name + exact field + normalized destination
    -> keychain:gcx:v2:<binding-digest>:<random-generation>
```

The destination includes relevant server/proxy/TLS identity. File-backed TLS material is captured before use, so a later path swap cannot replace the validated identity. Copied, foreign, legacy, or mismatched sentinels cannot trigger an ordinary keychain lookup. Missing, locked, or unavailable secrets are withheld with rejection evidence; unrelated writes preserve the original reference so repair remains possible. Explicit set/unset intent can replace or remove it. A locked store retains its typed `credentials.ErrLocked` cause.

Plaintext migration uses the same bindings. An incomplete binding or unavailable store leaves plaintext with a warning rather than manufacturing a bad reference. Deliberate keychain `off` mode never contacts the backend and writes plaintext to the mode-`0600` config. New credentials have a narrowly bounded fallback for a classified unavailable backend or an unusable brand-new item: only when no prior reference exists and any staged item is confirmed removed. Locked stores, existing references, mismatched readback, uncertain cleanup, policy/size/cancellation errors, and unknown failures fail closed.

### Durable writes

Credential and config replacement is a transaction:

```text
stage fresh random generation -> read back -> write and sync temporary YAML
  -> rename -> sync directory -> remove prior credential generation
```

The previous generation stays usable until the new file is durable. Failure before rename removes staged state; uncertain durability after rename preserves both generations. Cleanup failure rolls the file back only if every removed old generation was restored. Otherwise the durable new file is retained. Unchanged unresolved references survive unrelated writes without backend access; secret-free writes do not probe the keychain. Explicitly disabled storage may abandon an old generation while replacing its reference with plaintext. OAuth checks write/read/delete capability before exchange or refresh because a readable but unwritable store cannot safely retain a rotated token.

### Legacy migration

[`migrate.go`](../../internal/config/migrate.go) recognizes the pre-versioned inline-context format by shape. It creates same-named stacks, deduplicates identical Cloud entries, moves datasource defaults, and relocates the stack slug. Preflight compares the legacy effective view against independently converted atomic-entry layers. Unsafe overlaps fail before any side effect. Multiple sources migrate only in memory until each is explicitly migrated.

A single-source migration is serialized and creates a write-once `<file>.legacy.bak` with exact original bytes. It must match before reuse. Backups and replacements are durably synced, with mode `0600` on Unix and a restricted DACL on Windows. The backup can contain plaintext and is deliberately retained for rollback. Legacy keychain authority is accepted only by the controlled migrator for a securely owned trusted source; old accounts are not deleted. Read-only sources migrate in memory with a warning.

### Redaction

`config view` redacts by default. `secrets.Redact` walks fields tagged `datapolicy:"secret"`; provider maps use `providers.RedactSecrets` because maps have no struct tags. Unknown provider keys and unregistered providers are redacted by default. `--raw` deliberately bypasses redaction.

### Cloud destination ownership

A Cloud entry stores either a CAP or OAuth credential, with its exact API/OAuth origin pair and OAuth expiry/scopes. Setting one credential kind clears the other. If only one origin is configured, it supplies the other; with neither, loading derives one environment from referencing stacks or uses the production Cloud origin. Conflicting referenced environments fail with raw-edit recovery instructions. Loading never guesses where to send a shared credential.

Client construction, namespace resolution, and stack-ID discovery continue in [From resolved context to client](client-api-layer.md#from-resolved-context-to-client).

Global invocation options such as auto-approval are separate from connection configuration. Their behavior is documented in the [environment reference](../sources/cli-reference.md#environment-variables).
