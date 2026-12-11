package infinity

import (
	"strings"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/query/infinity"
)

// QueryExploreURL builds a Grafana Explore URL for an Infinity query. The
// query model is built by the query client's BuildQueryModel; Expr is the optional
// root selector and may be empty.
func QueryExploreURL(host string, query dsquery.ExploreQuery) string {
	if strings.TrimSpace(host) == "" || query.DatasourceUID == "" {
		return ""
	}

	from, to := dsquery.ExploreRange(query.From, query.To, false)

	q := infinity.BuildQueryModel(query.DatasourceType, query.DatasourceUID, query.Expr)

	return dsquery.BuildExploreURL(host, query.OrgID, dsquery.SinglePane(query.DatasourceUID, []any{q}, from, to, nil), nil)
}
