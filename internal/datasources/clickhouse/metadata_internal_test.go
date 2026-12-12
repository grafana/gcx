package clickhouse

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadataFilterClauseLiteral(t *testing.T) {
	// %, _ are LIKE wildcards and backslash escapes string literals in
	// ClickHouse; positionCaseInsensitive plus backslash doubling keeps the
	// filter literal.
	assert.Equal(t,
		`positionCaseInsensitive(name, 'A%B_C\\D''E') > 0`,
		metadataFilterClause("name", `A%B_C\D'E`))
	assert.Empty(t, metadataFilterClause("name", ""))
}

func TestListTablesSQLFilterAndLimit(t *testing.T) {
	assert.Contains(t, buildListTablesSQL("", "events", 500), "positionCaseInsensitive(name, 'events') > 0")
	assert.Contains(t, buildListTablesSQL("", "", 500), "LIMIT 501")
	assert.NotContains(t, buildListTablesSQL("", "", 0), "LIMIT")
}

func TestDiscoveryLimitValidation(t *testing.T) {
	opts := &listTablesOpts{}
	opts.setup(pflag.NewFlagSet("test", pflag.ContinueOnError))
	assert.Equal(t, 500, opts.Limit, "default cap preserved")
	opts.Limit = -1
	require.Error(t, opts.Validate(), "negative --limit rejected before I/O")
}
