# Provider versus resource placement

Consult only when placement remains unresolved; reuse an accepted placement decision rather than deriving it again.

## Choose the command owner and backend

First check whether the existing command surface covers the operation. For a new product workflow, extend the provider that owns it, or contribute a provider when the domain has no existing owner. Select its backend access separately:

| Backend and operation | Placement |
| --- | --- |
| Ordinary resource operation on a discoverable Grafana kind | Use the existing generic resource command and dynamic discovery. |
| Dedicated workflow over that native kind | Contribute a provider command and use [the native binding](../../../../docs/architecture/extensions.md#bind-a-native-resource). Discovery already supplies the resource kind. |
| Product API with an object that belongs in manifest workflows | [Declare a provider-backed resource](../../../../docs/architecture/extensions.md#declare-a-provider-backed-resource). Generic resource operations and dedicated CRUD share its typed operations and manifest conversion. |
| Product operation without a manifest contract | Contribute a domain command using the appropriate product client. |
| Datasource query by kind | Use the [datasource extension contract](../../../../docs/architecture/extensions.md#datasource-kinds-and-query-command-mounting). |

The [product vision](../../../../VISION.md) preserves both access paths for adapter-backed resources. The [output contract](../../../../DESIGN.md) requires structured CRUD results to agree across those paths. For where provider-specific docs live and when a provider warrants markdown at all, follow [provider vs. core placement](../../../../docs/contributing/doc-maintenance.md#provider-vs-core-placement).

## Auth Decision Matrix

Pick the row by **where the request goes and which credential it carries**, then take the transport from that destination — not the other way round.

| Auth model | ConfigKeys | Resolve with | Transport |
|------------|-----------|--------------|-----------|
| Grafana API on the stack host, SA token (including a different base path on that host) | Empty `[]` | `LoadGrafanaConfig` | `rest.HTTPClientFor` — destination is `cfg.Host` |
| Grafana Cloud org-level operation | Empty `[]` | `LoadCloudTokenConfig` | `httputils.NewDefaultClient(ctx)` |
| Grafana Cloud operation targeting a stack | Empty `[]` | `LoadCloudConfig` | `cloudCfg.HTTPClient(ctx)` for requests to `cfg.Host`; `httputils.NewDefaultClient(ctx)` for any other host |
| Product API authenticated directly, endpoint fixed or configurable | `[{Name: "token", Secret: true}]`, plus `{Name: "url"}` if the endpoint is configurable | `LoadDirectProviderSnapshot` | `httputils.NewDefaultClient(ctx)` |

Choose the loader for the request destination. Direct-auth product APIs use `LoadDirectProviderSnapshot` to check the endpoint and its credential together. Use `LoadProviderConfig` for non-secret settings. For the implementation, see [command configuration](../../../../docs/architecture/extensions.md#command-configuration) and [destination and credential selection](../../../../docs/architecture/config-and-clients.md#destination-and-credential-selection).

## Validation

Before committing to a provider, verify with a real API call. Probe through `bin/gcx api`, which takes the base URL and credentials from the configured context, so no token reaches the command line or the process table:

```bash
# Test if the K8s API serves it (if yes → no provider needed for CRUD;
#  non-CRUD operations still need placement analysis)
bin/gcx api /apis/ --jq '.groups[].name' | grep {product}

# Check whether the product API is reachable on this stack
bin/gcx api /api/plugins/{product}-app/resources/v1/
```

A probe that returns nothing is not proof the product has no API — it may be plan-gated, disabled on the configured stack, or served in another tenant. Treat an empty result as inconclusive: investigate the product's source code for route registration, and record the probe as `UNVERIFIED` if you could not run it against a stack where the product is enabled.
