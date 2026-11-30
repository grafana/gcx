# Architecture guides

Start with [the framework and its rules](../../ARCHITECTURE.md). Open a deep dive for the part of the operation you own.

| Question | Guide |
| --- | --- |
| How do I contribute provider commands, resource types, or datasource queries? | [Extension contracts](extensions.md) |
| Once a kind is available, how does gcx select, route, transform, and synchronize objects? | [Resource model and operations](resource-model.md) |
| How do files, context references, and overrides become the configuration for one invocation? | [Configuration](config-system.md) |
| How does a resolved context become an authenticated request on this host? | [Clients, authentication, and transport](client-api-layer.md) |

For a worked implementation, use the [provider recipe](../reference/provider-guide.md). For command grammar, output, and interaction, use the [design rules](../../DESIGN.md).
