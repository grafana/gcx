# Third-party extensions

**Status**: accepted

**PR**: [grafana/gcx#1873](https://github.com/grafana/gcx/pull/1873)

## Context

Every gcx command is compiled into the gcx binary, so the only way to add one is to land it in this repository. That doesn't suit commands that a partner, a customer or another team want to own and release themselves, such as a migration tool for one customer's legacy setup.

An extension is a separate program that adds a command to gcx. Someone installs it with `gcx ext install`, then runs it with `gcx ext NAME`. gcx calls it, and it can run gcx commands of its own, for example to read dashboards or create alerts.

## Decision

- **Commands live under `gcx ext NAME`.** gcx flags go before `NAME` and every argument after it reaches the extension unchanged. The `ext` verbs and a few likely future verbs (`search`, `info`, `describe`, `run`) are reserved, so an extension can't shadow them. Extensions never become top-level commands, which keeps them visibly third-party and stops them colliding with commands gcx adds later.
- **An extension is a [go-plugin](https://github.com/hashicorp/go-plugin) gRPC plugin.** gcx starts it as a child process and calls `Run`. The extension calls back into gcx through one generic `Host.Execute` call, which runs any gcx command in a new gcx process with the same context, config file and agent mode. An extension gets every gcx command, current and future, without SDK changes, and never handles credentials.
- **Output goes through `Host.Output`.** go-plugin's own stdio forwarding lost output written just before `Run` returned. The catch is that an extension's stdout and stderr are always pipes, so a prompt or terminal UI must open the terminal itself.
- **Binaries only.** go-plugin needs a gRPC handshake, so scripts aren't supported directly. A Go SDK (`extsdk`, a separate Go module) does the handshake. The protocol is in `extsdk/proto/extension.proto`, so other languages can implement it.
- **Installs come from git or a local directory.** A git install takes the highest semver tag and downloads that release's executable for the current OS and architecture, as listed in `gcx-extension.yaml`. There's no central index. A local install runs the executable in place, for development.
- **Checksums are optional and only check integrity.** Trust comes from the repository owner, as it does for any release download. An `sha256` in the manifest catches a corrupt or truncated download, not a malicious author.
- **No sandboxing.** An extension runs with the user's permissions. `gcx ext install` says so and asks for confirmation; agent mode needs `--force` or `GCX_AUTO_APPROVE`, so an agent can't be talked into installing one silently.
- **Experimental.** The grammar, manifest and protocol can still change.

## Alternatives considered

- **A plain subprocess that calls the `gcx` binary itself**, with the context passed in environment variables. It's simpler, but every extension would need to find gcx, pass the context and agent mode on every call, and parse output by hand. A wrong context means writing to the wrong stack.
- **A typed API per gcx command**, such as `ListDashboards`. Every new gcx command would need SDK and protocol changes.
- **Top-level commands (`gcx NAME`)**, as gh and kubectl do. Extensions would collide with commands gcx adds later and look like built-in ones.

## Consequences

- gcx's command output, mostly JSON, becomes an API that extensions depend on, with no schema or versioning promise yet.
- The protocol becomes a compatibility contract once `extsdk` is tagged. gcx and the SDK each keep a generated copy of it, and a test checks they match.
- Extensions don't appear in `gcx commands` or `gcx help-tree`, so agents can't discover them.
- Nothing gcx installs is reviewed. The install warning and docs say so.

The code is in `cmd/gcx/ext`, `internal/extensions` and `extsdk`. The user and publisher guide is [`docs/sources/guides/extensions.md`](../sources/guides/extensions.md).
