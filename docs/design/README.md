# CLI design guides

Start with [Designing gcx commands](../../DESIGN.md) for the rules shared by human and agent callers.

## Choose a guide

| Implementation question | Guide |
| --- | --- |
| Where does the operation belong, and how can a caller discover it? | [Command naming, help, and metadata](command-naming.md) |
| What authorizes a write or preview when nobody is at the terminal? | [Interaction and safety](safety.md) |
| Which protocol and format should a terminal, pipe, file, or agent receive? | [Result protocols and rendering](output.md) |
| How does the caller recognize failure, partial success, or cancellation? | [Errors and outcomes](errors.md) |

For an agent-facing change, start with the command catalog entry. Then check how the agent supplies input and authorization, consumes stdout, and interprets the diagnostic and exit status. For user-facing examples, see [using gcx with agents](../sources/use-gcx-with-agents.md). For local checks, see [contributing](../../CONTRIBUTING.md).
