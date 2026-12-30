package postgres

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadataFilterClauseLiteral(t *testing.T) {
	// %, _ and backslash are LIKE wildcards/escapes; POSITION keeps them literal.
	assert.Equal(t,
		`POSITION(LOWER('a%b_c\d''e') IN LOWER(table_name)) > 0`,
		metadataFilterClause("table_name", `A%B_C\D'E`))
	assert.Empty(t, metadataFilterClause("table_name", ""))
}

func TestListTablesSQLFilterAndLimit(t *testing.T) {
	assert.Contains(t, buildListTablesSQL("", "events", 500), "POSITION(LOWER('events') IN LOWER(table_name)) > 0")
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
