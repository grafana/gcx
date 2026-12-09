package influxdb

import (
	"strings"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/query/influxdb"
)

// QueryExploreURL builds a Grafana Explore URL for an InfluxDB query in the
// given query-language mode. The query model is built by the query
// client's BuildQueryModel.
func QueryExploreURL(host string, query dsquery.ExploreQuery, mode influxdb.Mode) string {
	if strings.TrimSpace(host) == "" || query.DatasourceUID == "" || strings.TrimSpace(query.Expr) == "" {
		return ""
	}

	from, to := dsquery.ExploreRange(query.From, query.To, false)

	q := influxdb.BuildQueryModel(query.DatasourceType, query.DatasourceUID, query.Expr, mode)

	return dsquery.BuildExploreURL(host, query.OrgID, dsquery.SinglePane(query.DatasourceUID, []any{q}, from, to, nil), nil)
}
