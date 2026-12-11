package errortracking_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/root"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/stretchr/testify/require"
)

// Cancel between file replacements, as soon as a real artifact has changed.
// This exercises the public command's partial receipt without a timing race.
type cancelOnWrite struct {
	context.Context //nolint:containedctx // This test context forwards all methods except its cancellation checkpoint.

	cancel context.CancelFunc
	js     string
}

func (c cancelOnWrite) Err() error {
	b, err := os.ReadFile(c.js)
	if err == nil && bytes.Contains(b, []byte("//# debugId=")) {
		c.cancel()
	}
	return c.Context.Err()
}

func TestPrepareReceipt(t *testing.T) {
	for _, tc := range []struct {
		name             string
		agent, interrupt bool
	}{{"agent success", true, false}, {"agent partial", true, true}, {"text partial", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := scratchEnv(t)
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("GCX_AGENT_SPILL_BYTES", "1")
			if tc.agent {
				agentMode(t)
			}
			js := write(t, dir, "app.js", browserJS)
			write(t, dir, "app.js.map", okMap)
			ctx := t.Context()
			if tc.interrupt {
				child, cancel := context.WithCancel(ctx)
				defer cancel()
				ctx = cancelOnWrite{child, cancel, js}
			}
			cmd := root.Command("test")
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(io.Discard)
			cmd.SetArgs([]string{"et", "sourcemaps", "prepare", js})
			err := cmd.ExecuteContext(ctx)
			if tc.interrupt {
				var emitted *gcxerrors.EmittedError
				require.ErrorAs(t, err, &emitted)
				require.Equal(t, gcxerrors.ExitPartialFailure, emitted.Code)
			} else {
				require.NoError(t, err)
			}
			if !tc.agent {
				require.Contains(t, out.String(), "⚠ Preparation stopped at")
				require.NotContains(t, out.String(), "✔")
				return
			}
			var r cmdio.ArtifactReceipt
			require.NoError(t, json.Unmarshal(out.Bytes(), &r))
			require.Equal(t, cmdio.ArtifactReceiptType, r.Type)
			if tc.interrupt {
				require.Len(t, r.Files, 1)
				require.Len(t, r.Failures, 1)
			} else {
				require.Len(t, r.Files, 2)
				require.Empty(t, r.Failures)
			}
		})
	}
}

func TestPrepareRetainsFilesystemError(t *testing.T) {
	dir := scratchEnv(t)
	js := write(t, dir, "app.js", browserJS)
	sm := write(t, dir, "app.js.map", okMap)
	require.NoError(t, os.Chmod(sm, 0))
	t.Cleanup(func() { require.NoError(t, os.Chmod(sm, 0o600)) })
	if f, err := os.Open(sm); err == nil {
		require.NoError(t, f.Close())
		t.Skip("file is readable with zero permissions")
	}
	_, err := prepare(t, js)
	require.ErrorIs(t, err, os.ErrPermission)
	require.Equal(t, gcxerrors.ExitGeneralError, exitCode(err))
	require.Contains(t, rendered(t, err), gcxerrors.SummaryFileAccessDenied)
	requireFileBytes(t, js, browserJS)
}
