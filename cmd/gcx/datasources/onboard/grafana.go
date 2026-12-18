package onboard

import (
	"context"
	"sync"

	cmdconfig "github.com/grafana/gcx/cmd/gcx/config"
	dsclient "github.com/grafana/gcx/internal/datasources"
	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

// lazyGrafana connects to Grafana on first use, so a dry run or an unconfirmed
// plan does not need Grafana configured.
type lazyGrafana struct {
	load func(context.Context) (flow.Grafana, error)
	once sync.Once
	g    flow.Grafana
	err  error
}

func (l *lazyGrafana) get(ctx context.Context) (flow.Grafana, error) {
	l.once.Do(func() { l.g, l.err = l.load(ctx) })
	return l.g, l.err
}

func (l *lazyGrafana) List(ctx context.Context) ([]flow.ExistingDatasource, error) {
	g, err := l.get(ctx)
	if err != nil {
		return nil, err
	}
	return g.List(ctx)
}

func (l *lazyGrafana) Create(ctx context.Context, spec flow.DatasourceSpec) (string, error) {
	g, err := l.get(ctx)
	if err != nil {
		return "", err
	}
	return g.Create(ctx, spec)
}

func (l *lazyGrafana) Health(ctx context.Context, uid string) (string, string, error) {
	g, err := l.get(ctx)
	if err != nil {
		return "", "", err
	}
	return g.Health(ctx, uid)
}

// grafanaAdapter adapts gcx's datasource transport to flow.Grafana. identityKey
// is the jsonData field that names the cloud identity a datasource uses, such
// as "clientEmail" or "clientId".
type grafanaAdapter struct {
	t           dsclient.Transport
	identityKey string
}

func newGrafana(ctx context.Context, configOpts *cmdconfig.Options, identityKey string) (flow.Grafana, error) {
	restCfg, err := configOpts.LoadGrafanaConfig(ctx)
	if err != nil {
		return nil, err
	}
	t, err := dsclient.NewTransport(restCfg)
	if err != nil {
		return nil, err
	}
	return grafanaAdapter{t: t, identityKey: identityKey}, nil
}

func (g grafanaAdapter) List(ctx context.Context) ([]flow.ExistingDatasource, error) {
	list, err := g.t.List(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]flow.ExistingDatasource, 0, len(list))
	for _, ds := range list {
		identity, _ := ds.JSONData[g.identityKey].(string)
		out = append(out, flow.ExistingDatasource{UID: ds.UID, Name: ds.Name, Type: ds.Type, Identity: identity})
	}
	return out, nil
}

func (g grafanaAdapter) Create(ctx context.Context, spec flow.DatasourceSpec) (string, error) {
	created, err := g.t.Create(ctx, &dsclient.Datasource{
		Name:           spec.Name,
		Type:           spec.Type,
		Access:         "proxy",
		JSONData:       spec.JSONData,
		SecureJSONData: spec.Secure,
	})
	if err != nil {
		return "", err
	}
	return created.UID, nil
}

func (g grafanaAdapter) Health(ctx context.Context, uid string) (string, string, error) {
	r, err := g.t.Health(ctx, uid)
	if err != nil {
		return "", "", err
	}
	return r.Status, r.Message, nil
}
