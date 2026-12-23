package output_test

import (
	"bytes"
	"errors"
	"testing"

	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

// recorder logs which stream each write lands on, so ordering across stdout
// and stderr is observable.
type recorder struct {
	log  *[]string
	name string
}

func (r recorder) Write(p []byte) (int, error) {
	*r.log = append(*r.log, r.name)
	return len(p), nil
}

func newJSONOptions(t *testing.T) *cmdio.Options {
	t.Helper()
	opts := &cmdio.Options{}
	opts.BindFlags(pflag.NewFlagSet("t", pflag.ContinueOnError))
	opts.OutputFormat = "json"
	return opts
}

func testMeta() *cmdio.ListMeta {
	return cmdio.AttachListMeta(&cmdio.ListMeta{Truncated: true, Returned: 2}, []string{"gcx", "x", "list"})
}

func TestEncodeListPageEmitsHintAfterPayload(t *testing.T) {
	var order []string
	err := newJSONOptions(t).EncodeListPage(recorder{&order, "stdout"}, recorder{&order, "stderr"}, map[string]any{"items": []int{1}}, testMeta())
	require.NoError(t, err)
	require.NotEmpty(t, order)
	assert.Equal(t, "stderr", order[len(order)-1], "hint must be the last write")
	assert.Equal(t, "stdout", order[0])
}

func TestEncodeListPageSkipsHintWhenEncodeFails(t *testing.T) {
	var stderr bytes.Buffer
	err := newJSONOptions(t).EncodeListPage(failingWriter{}, &stderr, map[string]any{"items": []int{1}}, testMeta())
	require.Error(t, err)
	assert.Empty(t, stderr.String())
}

func TestEncodeListPageNilMetaEmitsNoHint(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.NoError(t, newJSONOptions(t).EncodeListPage(&stdout, &stderr, map[string]any{"items": []int{1}}, nil))
	assert.NotEmpty(t, stdout.String())
	assert.Empty(t, stderr.String())
}
