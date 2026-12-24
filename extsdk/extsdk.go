// Package extsdk is the Go SDK for gcx extensions.
//
// An extension is an executable that calls [Serve] from main. gcx starts an
// extension with go-plugin when a user runs `gcx ext <name> [args...]`. All
// arguments defined after the extension name are passed directly as args to
// the [RunFunc] given to [Serve].
package extsdk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/grafana/gcx/extsdk/internal/extensionpb"
	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"google.golang.org/grpc"
)

// ProtocolVersion is the extension protocol version.
const ProtocolVersion = 1

// These handshake values must match those in gcx's internal/extensions package.
const (
	magicCookieKey   = "GCX_EXTENSION"
	magicCookieValue = "gcx-extension"
	pluginName       = "extension"
)

// RunFunc implements an extension. args are the arguments that follow the
// extension name when the extension is invoked. ctx is cancelled if gcx is
// interrupted.
//
// Output written to os.Stdout and os.Stderr is forwarded to gcx's own
// streams. A returned error is printed to stderr. A nil error exits 0, an
// error of type [*ExitError] exits with its code. Any other error exits 1.
type RunFunc func(ctx context.Context, gcx *GCX, args []string) error

// Serve runs the extension. The extension is stopped by gcx once run is called
// and returns.
//
// Serve should be the only function that is called by main in the extension.
// gcx kills extensions shortly after run returns, so any logic after Serve may
// get interrupted.
func Serve(run RunFunc) {
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: handshake(),
		Plugins:         map[string]plugin.Plugin{pluginName: &extensionPlugin{run: run}},
		GRPCServer:      plugin.DefaultGRPCServer,
		Logger:          hclog.NewNullLogger(),
	})
}

// Request is one gcx command.
type Request struct {
	// Args are gcx arguments without the binary name, e.g.
	// {"dashboards", "list", "-o", "json"}.
	Args []string
	// Stdin is the command's standard input. It can be used alongside Args to
	// "pipe" more arbitrary data to a gcx command, for example, with `-d @-` for
	// `gcx api`, which sends Stdin as the request body:
	//
	//	extsdk.Request{
	//		Args:  []string{"api", "/api/dashboards/db", "-X", "POST", "-d", "@-"},
	//		Stdin: body,
	//	}
	//
	// Stdin can also be used with `-f -` Args, for commands that read a manifest,
	// such as `gcx datasources create`:
	//
	//	extsdk.Request{
	//		Args:  []string{"datasources", "create", "-f", "-"},
	//		Stdin: manifest,
	//	}
	//
	// Stdin can be used instead of pasting large value literals in as arguments
	// in Args.s
	Stdin []byte
}

// Result is the output of a gcx command.
type Result struct {
	Stdout   []byte
	Stderr   []byte
	ExitCode int
}

// Err returns an [*ExitError] when the command exited non-zero. The message
// comes from gcx's JSON error document when there is one, else from stderr.
func (r *Result) Err() error {
	if r.ExitCode == 0 {
		return nil
	}
	// gcx prefixes its own error messages, and so does Serve. Later lines
	// hold details and suggestions meant for a terminal.
	msg, _, _ := strings.Cut(strings.TrimSpace(string(r.Stderr)), "\n")
	msg = strings.TrimSpace(strings.TrimPrefix(msg, "Error: "))
	var doc struct {
		Error struct {
			Summary string `json:"summary"`
			Details string `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(r.Stdout, &doc) == nil && doc.Error.Summary != "" {
		msg = doc.Error.Summary
		if doc.Error.Details != "" {
			msg += ": " + doc.Error.Details
		}
	}
	if msg == "" {
		msg = fmt.Sprintf("gcx exited with status %d", r.ExitCode)
	}
	return &ExitError{Code: r.ExitCode, Message: msg}
}

// DecodeJSON returns [Result.Err] when the command exited non-zero, else
// decodes its stdout into out.
//
// Run Execute with -o json when using DecodeJSON.
func (r *Result) DecodeJSON(out any) error {
	if err := r.Err(); err != nil {
		return err
	}
	if err := json.Unmarshal(r.Stdout, out); err != nil {
		return fmt.Errorf("decode gcx JSON output: %w", err)
	}
	return nil
}

// ExitError is a non-zero exit status. Return one from a [RunFunc] to exit
// with a specific code from 1 to 255. Any other code exits 1.
type ExitError struct {
	Code    int
	Message string
}

// Error returns the error message from [ExitError].
func (e *ExitError) Error() string { return e.Message }

// GCX runs gcx commands on behalf of the extension. Each command runs in a
// new gcx process that uses the context and configuration the extension was
// started with.
type GCX struct {
	host                extensionpb.HostClient
	agentMode           bool
	interactive         bool
	contextName, server string
}

// AgentMode reports whether gcx runs in agent mode. gcx defaults to JSON
// output in agent mode.
func (g *GCX) AgentMode() bool { return g.agentMode }

// Interactive reports whether a person is using the extension in a terminal,
// so it can ask them questions or show a terminal UI. It is false when gcx's
// input or output is redirected, such as in a script or a pipe, or when gcx
// is run by an agent (see [GCX.AgentMode]).
//
// The extension's os.Stdin is gcx's own input, so it can read keypresses
// from it. But to draw a prompt or terminal UI, open the terminal directly.
func (g *GCX) Interactive() bool { return g.interactive }

// ContextName returns the current gcx context when the extension was called,
// or "" when gcx couldn't load its configuration.
func (g *GCX) ContextName() string { return g.contextName }

// Server returns the current gcx context's Grafana server URL, or "" when it
// has none.
func (g *GCX) Server() string { return g.server }

// Execute runs a gcx command and returns buffered output in Result.
//
// err is only not nil if the gcx command could not be run. If gcx runs and
// returns a non-zero exit code, Execute returns the exit code and output in
// Result, and err is nil. This allows callers to get partial results.
func (g *GCX) Execute(ctx context.Context, req Request) (*Result, error) {
	var stdout, stderr bytes.Buffer
	code, err := g.run(ctx, req, &stdout, &stderr)
	if err != nil {
		return nil, err
	}
	return &Result{Stdout: stdout.Bytes(), Stderr: stderr.Bytes(), ExitCode: code}, nil
}

// Stream runs a gcx command and writes its stdout and stderr to the writers
// as they arrive, then returns the command's exit code once the gcx command
// returns. Passing nil for stderr is valid, and the stream will be discarded.
//
// Use Stream when you want to stream output from the gcx command, instead of
// waiting for the entire response to load into a buffer.
//
// Like with [GCX.Execute], error will only be not nil if the gcx command
// failed to run. Turn a non-zero exit code into an error by capturing stderr
// and using [Result.Err]:
//
//	var stderr bytes.Buffer
//	code, err := gcx.Stream(ctx, req, w, &stderr)
//	if err == nil {
//		err = (&extsdk.Result{Stderr: stderr.Bytes(), ExitCode: code}).Err()
//	}
func (g *GCX) Stream(ctx context.Context, req Request, stdout, stderr io.Writer) (int, error) {
	if stderr == nil {
		stderr = io.Discard
	}
	return g.run(ctx, req, stdout, stderr)
}

func (g *GCX) run(ctx context.Context, req Request, stdout, stderr io.Writer) (int, error) {
	stream, err := g.host.Execute(ctx, &extensionpb.ExecuteRequest{Args: req.Args, Stdin: req.Stdin})
	if err != nil {
		return 0, rpcError(ctx, err)
	}
	for {
		event, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = errors.New("gcx ended the command without an exit code")
			}
			return 0, rpcError(ctx, err)
		}
		if out := event.GetOutput(); out != nil {
			w := stdout
			if out.GetStream() == extensionpb.OutputChunk_STREAM_STDERR {
				w = stderr
			}
			if _, err := w.Write(out.GetData()); err != nil {
				return 0, fmt.Errorf("write gcx output: %w", err)
			}
			continue
		}
		return int(event.GetExitCode()), nil
	}
}

func rpcError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

func handshake() plugin.HandshakeConfig {
	return plugin.HandshakeConfig{
		ProtocolVersion:  ProtocolVersion,
		MagicCookieKey:   magicCookieKey,
		MagicCookieValue: magicCookieValue,
	}
}

type extensionPlugin struct {
	plugin.NetRPCUnsupportedPlugin

	run RunFunc
}

func (p *extensionPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	extensionpb.RegisterExtensionServer(s, &extensionServer{run: p.run, broker: broker})
	return nil
}

func (p *extensionPlugin) GRPCClient(context.Context, *plugin.GRPCBroker, *grpc.ClientConn) (any, error) {
	return nil, errors.New("extsdk only serves extensions")
}

type extensionServer struct {
	extensionpb.UnimplementedExtensionServer

	run    RunFunc
	broker *plugin.GRPCBroker
}

func (s *extensionServer) Run(ctx context.Context, req *extensionpb.RunRequest) (*extensionpb.RunResponse, error) {
	conn, err := s.broker.Dial(req.GetHostBrokerId())
	if err != nil {
		return nil, fmt.Errorf("connect to gcx: %w", err)
	}
	defer conn.Close()

	host := extensionpb.NewHostClient(conn)
	output, err := host.Output(ctx)
	if err != nil {
		return nil, fmt.Errorf("connect to gcx output: %w", err)
	}
	code, err := captureOutput(output, func() int {
		gcx := &GCX{
			host:        host,
			agentMode:   req.GetAgentMode(),
			interactive: req.GetInteractive(),
			contextName: req.GetContext(),
			server:      req.GetServer(),
		}
		return exitCode(s.run(ctx, gcx, req.GetArgs()))
	})
	if err != nil {
		return nil, fmt.Errorf("send output to gcx: %w", err)
	}
	return &extensionpb.RunResponse{ExitCode: int32(code)}, nil //nolint:gosec // exit codes fit in int32
}

// captureOutput sends everything written to os.Stdout and os.Stderr during
// fn to gcx, and returns once gcx has received it. go-plugin's own stdio
// forwarding can drop output written just before Run returns.
func captureOutput(stream extensionpb.Host_OutputClient, fn func() int) (int, error) {
	stdout, stderr := os.Stdout, os.Stderr
	defer func() { os.Stdout, os.Stderr = stdout, stderr }()

	var mu sync.Mutex // gRPC streams do not support concurrent sends
	var sendErr error
	var wg sync.WaitGroup
	forward := func(target **os.File, kind extensionpb.OutputChunk_Stream) error {
		r, w, err := os.Pipe()
		if err != nil {
			return err
		}
		*target = w
		wg.Go(func() {
			defer r.Close()
			buf := make([]byte, 32<<10)
			for {
				n, err := r.Read(buf)
				if n > 0 {
					mu.Lock()
					if sendErr == nil {
						sendErr = stream.Send(&extensionpb.OutputChunk{Stream: kind, Data: buf[:n]})
					}
					mu.Unlock()
				}
				if err != nil {
					return
				}
			}
		})
		return nil
	}
	if err := forward(&os.Stdout, extensionpb.OutputChunk_STREAM_STDOUT); err != nil {
		return 0, err
	}
	if err := forward(&os.Stderr, extensionpb.OutputChunk_STREAM_STDERR); err != nil {
		os.Stdout.Close()
		wg.Wait()
		return 0, err
	}

	code := fn()
	os.Stdout.Close()
	os.Stderr.Close()
	wg.Wait()
	if sendErr != nil {
		return code, sendErr
	}
	_, err := stream.CloseAndRecv()
	return code, err
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	code := 1
	var exit *ExitError
	// Codes outside 1-255 would wrap or read as success, so they exit 1.
	if errors.As(err, &exit) && exit.Code >= 1 && exit.Code <= 255 {
		code = exit.Code
	}
	if msg := err.Error(); msg != "" {
		fmt.Fprintln(os.Stderr, "Error:", msg)
	}
	return code
}
