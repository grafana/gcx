package knowledgegraph_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/query/dataframe"
	"github.com/grafana/gcx/internal/query/knowledgegraph"
	"github.com/grafana/gcx/internal/queryerror"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func kpiFrame(labels map[string]string, values ...any) dataframe.Frame {
	times := make([]any, len(values))
	for i := range values {
		times[i] = float64(1700000000000 + int64(i)*60000)
	}
	return dataframe.Frame{
		Schema: dataframe.Schema{Fields: []dataframe.Field{
			{Name: "Time", Type: "time"},
			{Name: "Value", Type: "number", Labels: labels},
		}},
		Data: dataframe.Data{Values: [][]any{times, values}},
	}
}

func TestResultFromResponse_SeveralSeriesPerEntity(t *testing.T) {
	base := map[string]string{"entity": "checkout", "entity_type": "Service", "env": "prod", "site": "eu", "namespace": "shop"}
	with := func(k, v string) map[string]string {
		l := map[string]string{k: v}
		maps.Copy(l, base)
		return l
	}
	resp := dataframe.Response{Results: map[string]dataframe.Result{"A": {Frames: []dataframe.Frame{
		kpiFrame(with("asserts_request_type", "outbound"), 2.0),
		kpiFrame(with("asserts_request_type", "inbound"), 1.0),
	}}}}

	r, err := knowledgegraph.ResultFromResponse(knowledgegraph.KPIQuery{KPI: "RequestRate"}, "kg-1", resp)
	require.NoError(t, err)
	require.Len(t, r.Series, 2)
	assert.Equal(t, map[string]string{"asserts_request_type": "inbound"}, r.Series[0].Labels, "the extra labels tell the series apart and order them")
	assert.Equal(t, "asserts_request_type=outbound", r.Series[1].LabelString())
	assert.Equal(t, "eu", r.Series[0].Site)
}

func TestResultFromResponse_Errors(t *testing.T) {
	_, err := knowledgegraph.ResultFromResponse(knowledgegraph.KPIQuery{}, "kg-1", dataframe.Response{})
	var apiErr *queryerror.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadGateway, apiErr.StatusCode, "a response without A")

	_, err = knowledgegraph.ResultFromResponse(knowledgegraph.KPIQuery{}, "kg-1", dataframe.Response{Results: map[string]dataframe.Result{"A": {Error: "unknown KPI Foo"}}})
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode, "an in-band error without a status reads as a bad request")
	assert.Contains(t, apiErr.Message, "unknown KPI Foo")
}

func TestFrameSeries_LastIsTheLastNonNullSample(t *testing.T) {
	series := knowledgegraph.FrameSeries(kpiFrame(map[string]string{"entity": "cart"}, 1.0, 3.0, nil), false)
	require.Len(t, series, 1)
	s := series[0]
	require.NotNil(t, s.Last)
	assert.InDelta(t, 3.0, *s.Last.Value, 0)
	require.NotNil(t, s.Avg)
	assert.InDelta(t, 2.0, *s.Avg, 1e-9, "the average of the non-null samples")
	require.NotNil(t, s.Max)
	assert.InDelta(t, 3.0, *s.Max, 0)
	assert.Equal(t, time.UnixMilli(1700000060000).UTC(), s.Last.Time)
	assert.Nil(t, s.Points, "points only when asked for")

	series = knowledgegraph.FrameSeries(kpiFrame(map[string]string{"entity": "cart"}, nil, nil), true)
	require.Len(t, series, 1)
	s = series[0]
	assert.Nil(t, s.Last, "no last without a value")
	assert.Nil(t, s.Avg)
	assert.Nil(t, s.Max)
	assert.Len(t, s.Points, 2)

	assert.Empty(t, knowledgegraph.FrameSeries(dataframe.Frame{}, false), "a frame without fields, such as one that only carries a notice")
}

func TestFrameSeries_WideFrameKeepsEveryNumericField(t *testing.T) {
	f := dataframe.Frame{
		Schema: dataframe.Schema{Fields: []dataframe.Field{
			{Name: "Time", Type: "time"},
			{Name: "Request rate", Type: "number", Labels: map[string]string{"entity": "checkout", "asserts_request_type": "inbound"}},
			{Name: "Request rate", Type: "number", Labels: map[string]string{"entity": "checkout", "asserts_request_type": "outbound"}},
		}},
		Data: dataframe.Data{Values: [][]any{
			{float64(1700000000000), float64(1700000060000)},
			{1.0, 3.0},
			{10.0, 20.0},
		}},
	}
	series := knowledgegraph.FrameSeries(f, true)
	require.Len(t, series, 2, "a second numeric field sharing the time field is a second series")
	assert.Equal(t, "asserts_request_type=inbound", series[0].LabelString())
	require.NotNil(t, series[0].Avg)
	assert.InDelta(t, 2.0, *series[0].Avg, 1e-9)
	assert.Len(t, series[0].Points, 2)
	assert.Equal(t, "asserts_request_type=outbound", series[1].LabelString())
	require.NotNil(t, series[1].Max)
	assert.InDelta(t, 20.0, *series[1].Max, 0)
	assert.Equal(t, time.UnixMilli(1700000060000).UTC(), series[1].Points[1].Time)
}

func TestCatalog_MissingRouteIsAnOlderPlugin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	c, err := knowledgegraph.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}}, "kg-1")
	require.NoError(t, err)

	_, err = c.Catalog(context.Background(), "")
	var apiErr *queryerror.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusNotFound, apiErr.StatusCode)
	assert.True(t, apiErr.Experimental)
	assert.True(t, apiErr.CloudOnly)
}

func TestCatalog_NullKPIsIsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"enabled": true, "kpis": null}`))
	}))
	t.Cleanup(srv.Close)
	c, err := knowledgegraph.NewClient(config.NamespacedRESTConfig{Config: rest.Config{Host: srv.URL}}, "kg-1")
	require.NoError(t, err)

	catalog, err := c.Catalog(context.Background(), "")
	require.NoError(t, err)
	assert.NotNil(t, catalog.KPIs, "encodes as [], not null")
	assert.Empty(t, catalog.KPIs)
}
