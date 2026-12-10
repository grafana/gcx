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

The SDK gives an extension the ability to use gcx as a data layer. The SDK has two methods that help get data from a Grafana instance with gcx:

- `GCX.Execute` runs any gcx command in a new gcx process and returns its stdout, stderr and exit code.
- `GCX.Stream` writes a command's stdout and stderr to `io.Writer`s as the command writes them, for output that only ends when the command exits, such as server-sent events. It returns the exit code, and its error is only non-nil when the command couldn't run, as with `Execute`. Pass `os.Stderr` to show gcx's warnings and errors to the user as they happen, or `nil` to discard them. To report a failed command, capture stderr too, for example with `io.MultiWriter(os.Stderr, &buf)`, and call `(&extsdk.Result{Stderr: buf.Bytes(), ExitCode: code}).Err()`.

Some more notes about extensions:

- Commands use the same context, configuration file and agent mode as the user's `gcx ext` run, so the extension doesn't need to handle credentials. Flags in `Request.Args` override them.
- Authors should write the extension's own output to `os.Stdout` and `os.Stderr`. `gcx` forwards both while the `RunFunc` runs; output written after it returns, for example by a goroutine, is lost.
- Authors should return an `*extsdk.ExitError` to exit with a specific code from 1 to 255. Any other code, or any other error, exits 1. A returned error is printed to stderr as `Error: <message>`.
- `GCX.AgentMode()` reports whether gcx runs in agent mode, so an extension can print JSON instead of text, or refuse to start a terminal UI an agent can't use.
- `GCX.Interactive()` reports whether gcx's stdin and stdout are both terminals outside agent mode. The extension's own stdout and stderr are always pipes, so a prompt or terminal UI must open the terminal itself, for example `/dev/tty`.
- `GCX.ContextName()` and `GCX.Server()` return the context the extension's commands use and its Grafana URL, for example to link to Grafana. Neither carries credentials. `ContextName()` is empty when gcx couldn't load its configuration.
- `Result.DecodeJSON` decodes the stdout of a command run with `--output json`, after returning an `*ExitError` for any non-zero exit, so it never decodes gcx's error document into your value. It drops partial results; read `Result.Stdout` yourself when you want them.
- The error from `GCX.Execute` is only non-nil when the command couldn't run. A command that has a non-zero exit still returns its output, because gcx exits 4 on a partial failure but prints the results that succeeded. Therefore, check `Result.ExitCode`, or call `Result.Err()` to check whether the command succeeded.
- Command output has no size limit.
- `Request.Stdin` is the command's standard input, and is only read when `Request.Args` ask for it. For example, `-d @-` makes `gcx api` send `Stdin` as the request body, and `-f -` makes commands that read a manifest, such as `gcx datasources create`, read it from `Stdin`:

  ```go
  res, err := gcx.Execute(ctx, extsdk.Request{
      Args:  []string{"api", "/api/dashboards/db", "-X", "POST", "-d", "@-", "--output", "json"},
      Stdin: body,
  })

  res, err = gcx.Execute(ctx, extsdk.Request{
      Args:  []string{"datasources", "create", "-f", "-"},
      Stdin: manifest,
  })
  ```

  Use `Stdin` rather than passing data in `Args`: it can be up to about 64 MiB, and isn't limited in size by the operating system or visible to other users in the process list.

#### Other languages

We only provide an interface for Go, but extensions can in theory be written in other languages. Check the protocol definitions in [`proto/extension.proto`](proto/extension.proto). `Host.Execute` streams a command's output in chunks as it is written and sends its exit code as the last event, so output size isn't limited by gRPC's message size.

#### Protocol changes

After making changes to the protocol definition in `proto/extension.proto`, run `mise run generate:extsdk` from the repository root and commit the generated files. It regenerates both the SDK's code in `internal/extensionpb` and gcx's own copy in `../internal/extensions/extensionpb`.
