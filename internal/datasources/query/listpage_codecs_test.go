package query_test

import (
	"bytes"
	"strings"
	"testing"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/format"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/query/athena"
	"github.com/grafana/gcx/internal/query/tempo"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

func listIO(t *testing.T, format string) *cmdio.Options {
	t.Helper()
	opts := &cmdio.Options{}
	dsquery.RegisterCodecs(opts, false)
	cmdio.RegisterCSV(opts)
	opts.BindFlags(pflag.NewFlagSet("t", pflag.ContinueOnError))
	opts.OutputFormat = format
	require.NoError(t, opts.Validate())
	return opts
}

func namedPage(t *testing.T) cmdio.ListPage[cmdio.NamedItem] {
	t.Helper()
	items, r := cmdio.CompleteList([]cmdio.NamedItem{{Name: "db1"}, {Name: "db2"}, {Name: "db3"}}, 2)
	return cmdio.NewListPage(items, r, pflag.NewFlagSet("t", pflag.ContinueOnError), cmdio.ListOptions{Argv: []string{"gcx", "x", "--limit", "2"}})
}

func TestEncodeListAthenaStringListThroughQueryCodecs(t *testing.T) {
	page := namedPage(t)
	display := athena.StringList{Items: []string{"db1", "db2"}, Header: "DATABASE"}

	var table bytes.Buffer
	require.NoError(t, cmdio.EncodeList(listIO(t, "table"), &table, page, display))
	assert.Contains(t, table.String(), "DATABASE")
	assert.Contains(t, table.String(), "db2")
	assert.NotContains(t, table.String(), "gcx.list")

	var csv bytes.Buffer
	require.NoError(t, cmdio.EncodeList(listIO(t, "csv"), &csv, page, display))
	assert.Equal(t, "database\ndb1\ndb2\n", csv.String())
}

func TestEncodeListBaselineResultThroughQueryCodecs(t *testing.T) {
	cand := tempo.BaselineCandidate{TraceID: "t1", RootServiceName: "svc", RootTraceName: "op", StartTimeUnixNano: "1700000000000000000"}
	items, r := cmdio.CompleteList([]tempo.BaselineCandidate{cand}, 5)
	page := cmdio.NewListPage(items, r, pflag.NewFlagSet("t", pflag.ContinueOnError), cmdio.ListOptions{})
	display := &tempo.BaselineResult{SeedTraceID: "seed1", Candidates: items}

	for _, name := range []string{"table", "wide"} {
		var buf bytes.Buffer
		require.NoError(t, cmdio.EncodeList(listIO(t, name), &buf, page, display))
		assert.Contains(t, buf.String(), "Seed seed1", name)
		assert.Contains(t, buf.String(), "svc", name)
	}
}

func TestEncodeListTableAdapterThroughQueryCodecs(t *testing.T) {
	type wrapper struct{ Rows []cmdio.NamedItem }
	adapter := cmdio.TableAdapter[wrapper, cmdio.NamedItem]{
		Table: cmdio.Table[cmdio.NamedItem]{Columns: []cmdio.Column[cmdio.NamedItem]{{Header: "NAME", Content: func(i cmdio.NamedItem) string { return i.Name }}}},
		Rows:  func(w wrapper) ([]cmdio.NamedItem, error) { return w.Rows, nil },
	}
	page := namedPage(t)
	opts := &cmdio.Options{}
	opts.RegisterCustomCodec("table", adapter.Codec("table"))
	opts.BindFlags(pflag.NewFlagSet("t", pflag.ContinueOnError))
	opts.OutputFormat = "table"
	var buf bytes.Buffer
	require.NoError(t, cmdio.EncodeList(opts, &buf, page, wrapper{Rows: page.Items}))
	assert.Contains(t, buf.String(), "NAME")
	assert.Contains(t, buf.String(), "db1")
}

func TestQueryCodecsKeepListEnvelopeOrder(t *testing.T) {
	page := namedPage(t)

	var y bytes.Buffer
	require.NoError(t, cmdio.EncodeList(listIO(t, "yaml"), &y, page, nil))
	var keys []string
	for line := range strings.SplitSeq(y.String(), "\n") {
		if line != "" && line[0] != ' ' && line[0] != '-' {
			keys = append(keys, strings.SplitN(line, ":", 2)[0])
		}
	}
	assert.Equal(t, []string{"type", "schema_version", "metadata", "items"}, keys, y.String())

	var j bytes.Buffer
	require.NoError(t, cmdio.EncodeList(listIO(t, "json"), &j, page, nil))
	s := j.String()
	assert.Less(t, strings.Index(s, `"type"`), strings.Index(s, `"schema_version"`))
	assert.Less(t, strings.Index(s, `"schema_version"`), strings.Index(s, `"metadata"`))
	assert.Less(t, strings.Index(s, `"metadata"`), strings.Index(s, `"items"`))
}

type wrapperYAMLItem struct {
	Base

	RootServiceName string
	Note            string `json:"note"`
}

type Base struct {
	ID string `json:"id"`
}

func TestQueryYAMLCodecListItemsMatchDefaultCodec(t *testing.T) {
	items := []wrapperYAMLItem{{Base{"i1"}, "svc", "a\r\nb: c"}}
	_, r := cmdio.CompleteList(items, 5)
	page := cmdio.NewListPage(items, r, pflag.NewFlagSet("t", pflag.ContinueOnError), cmdio.ListOptions{})

	var got bytes.Buffer
	require.NoError(t, cmdio.EncodeList(listIO(t, "yaml"), &got, page, nil))

	var def bytes.Buffer
	require.NoError(t, format.NewYAMLCodec().Encode(&def, page))
	var a, b any
	require.NoError(t, yaml.Unmarshal(got.Bytes(), &a))
	require.NoError(t, yaml.Unmarshal(def.Bytes(), &b))
	assert.Equal(t, b, a)
	assert.Contains(t, got.String(), "RootServiceName: svc")
	assert.True(t, strings.HasPrefix(got.String(), "type: gcx.list\nschema_version: \"1\"\nmetadata:\n"), got.String())
}
