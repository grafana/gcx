package mssql

import (
	"testing"

	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadataFilterClauseLiteral(t *testing.T) {
	// %, _ and backslash are LIKE wildcards/escapes; CHARINDEX keeps them literal.
	assert.Equal(t,
		`CHARINDEX(LOWER('a%b_c\d''e'), LOWER(TABLE_NAME)) > 0`,
		metadataFilterClause("TABLE_NAME", `A%B_C\D'E`))
	assert.Empty(t, metadataFilterClause("TABLE_NAME", ""))
}

func TestListTablesSQLFilterAndLimit(t *testing.T) {
	assert.Contains(t, buildListTablesSQL("", "events", 0), "CHARINDEX(LOWER('events'), LOWER(TABLE_NAME)) > 0")
	assert.Contains(t, buildListTablesSQL("", "", 10), "TOP (11)")
	assert.NotContains(t, buildListTablesSQL("", "", 0), "TOP")
}

func TestDiscoveryLimitValidation(t *testing.T) {
	opts := &listTablesOpts{}
	opts.setup(pflag.NewFlagSet("test", pflag.ContinueOnError))
	assert.Equal(t, 0, opts.Limit, "unlimited by default, as before")
	opts.Limit = -1
	require.Error(t, opts.Validate(), "negative --limit rejected before I/O")
}
