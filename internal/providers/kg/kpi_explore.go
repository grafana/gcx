package kg

import (
	"strconv"
	"strings"
	"time"

	dsquery "github.com/grafana/gcx/internal/datasources/query"
	"github.com/grafana/gcx/internal/query/knowledgegraph"
)

// kpiExploreDomain is the only domain whose KPIs the editor can chart.
const kpiExploreDomain = "metrics"

// KPIExploreURL builds a Grafana Explore URL that charts the KPI query q, the
// one QueryKPI ran. base supplies the datasource UID, the time range and the
// org ID; base.Expr is unused.
//
// The link differs from the executed query only where the editor needs it to:
//   - The editor names KPIs bare and knows only the metrics domain's, so
//     metrics.RequestRate becomes RequestRate. A KPI of another domain gets no
//     link rather than one to the metrics KPI of the same name. Today's
//     datasource rejects such KPIs, but builds that define them exist.
//   - kpiFormat picks the chart over the table.
//   - cypherApi is v2, as the editor sets on the queries it creates; without
//     it the editor treats the query as written for the legacy endpoint. The
//     KPI result is the same either way: the datasource resolves a KPI query's
//     entities the same way whatever cypherApi says.
//
// The editor keeps the KPI only when a typed node pattern in the Cypher, such
// as (n:Service), names an entity type the KPI applies to; otherwise Explore
// opens the Cypher's graph instead.
func KPIExploreURL(host string, base dsquery.ExploreQuery, q knowledgegraph.KPIQuery) string {
	kpi := q.KPI
	if domain, bare, ok := strings.Cut(kpi, "."); ok {
		if domain != kpiExploreDomain {
			return ""
		}
		kpi = bare
	}
	if strings.TrimSpace(host) == "" || base.DatasourceUID == "" || strings.TrimSpace(q.Cypher) == "" || strings.TrimSpace(kpi) == "" {
		return ""
	}
	from, to := dsquery.ExploreRange(base.From, base.To, false)
	model := knowledgegraph.KPIQueryModel(base.DatasourceUID, q)
	model["kpi"] = kpi
	model["kpiFormat"] = "time_series"
	model["cypherApi"] = "v2"
	return dsquery.BuildExploreURL(host, base.OrgID, dsquery.SinglePane(base.DatasourceUID, []any{model}, from, to, nil), nil)
}

// exploreRange renders the window for an Explore link. --since and the
// default stay relative to now. --from/--to become the epoch milliseconds
// they resolved to, so the link shows the window this run queried: Explore
// reads a bare number as milliseconds where --from also takes Unix seconds,
// and Grafana's datemath differs from gcx's, for example in what a month is.
func (w *queryWindowFlags) exploreRange(start, end time.Time) (string, string) {
	switch {
	case w.since != "":
		return dsquery.DatemathFrom(w.since), "now"
	case w.from != "":
		return strconv.FormatInt(start.UnixMilli(), 10), strconv.FormatInt(end.UnixMilli(), 10)
	default:
		return "now-1h", "now"
	}
}
