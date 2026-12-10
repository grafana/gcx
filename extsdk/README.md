# gcx extension SDK

`github.com/grafana/gcx/extsdk` is the Go SDK for [gcx extensions](../docs/sources/guides/extensions.md). An extension communicates with `gcx` using [go-plugin](https://github.com/hashicorp/go-plugin).

> [!NOTE]
> gcx extensions are experimental. The SDK interface should be considered unstable.

Here is an example extension, which fetches a Grafana instance's version from gcx:

```go
package main

import (
	"context"
	"fmt"

	"github.com/grafana/gcx/extsdk"
)

func main() {
	extsdk.Serve(func(ctx context.Context, gcx *extsdk.GCX, args []string) error {
		res, err := gcx.Execute(ctx, extsdk.Request{Args: []string{"api", "/api/frontend/settings", "--output", "json"}})
		if err != nil {
			return err
		}
		var settings struct {
			BuildInfo struct {
				Version string `json:"version"`
			} `json:"buildInfo"`
		}
		if err := res.DecodeJSON(&settings); err != nil {
			return err
		}
		fmt.Println("Grafana", settings.BuildInfo.Version)
		return nil
	})
}
```

The SDK gives an extension the ability to use gcx as a data layer. The SDK has these methods to help get data from a Grafana instance with gcx:

- `GCX.Execute` runs any gcx command in a new gcx process and returns its stdout, stderr and exit code.
- `GCX.Stream` allows you to stream a gcx command's output, instead of waiting for them to buffer. This is useful for streaming output such as server-sent events.
- `GCX.ExperimentalDo` sends one HTTP request to the stack from the gcx process that runs the extension, like `gcx api` without starting a new process each time. It returns `ErrExperimentalHTTPUnsupported` when the gcx running the extension is too old, so you can fall back to `gcx api` through `GCX.Execute`. Like everything prefixed `Experimental`, it may change or be removed in any release.

There are some other methods for understanding the context from which the extension is called:

- `GCX.AgentMode()` reports whether gcx runs in agent mode (JSON output by default).
- `GCX.Interactive()` reports whether gcx's stdin and stdout are both terminals. The extension's own stdout and stderr are always pipes, so a prompt or terminal UI must open the terminal itself, for example `/dev/tty`.
- `GCX.ContextName()` returns the current gcx context at the time the extension is invoked.
- `GCX.Server()` returns the current gcx context's Grafana URL, for example to link to Grafana.

Some more notes about extensions:

- Commands use the same context, configuration file and agent mode as `gcx` when it calls the extension. The extension doesn't need to handle credentials. You can override these when calling gcx commands from your extension by using `Request.Args`.
- Return an `*extsdk.ExitError` to exit with a specific code from 1 to 255. Any other code, or any other error, exits 1. A returned error is printed to stderr as `Error: <message>`.
- The error from `GCX.Execute` is only non-nil when the command couldn't run. Error responses from gcx commands are captured in `Result`.

#### Other languages

We only provide an interface for Go, but extensions can in theory be written in other languages. Check the protocol definitions in [`proto/extension.proto`](proto/extension.proto). `Host.Execute` streams a command's output in chunks as it is written and sends its exit code as the last event, so output size isn't limited by gRPC's message size.

#### Protocol changes

After making changes to the protocol definition in `proto/extension.proto`, run `mise run generate:extsdk` from the repository root and commit the generated files. It regenerates both the SDK's code in `internal/extensionpb` and gcx's own copy in `../internal/extensions/extensionpb`.
