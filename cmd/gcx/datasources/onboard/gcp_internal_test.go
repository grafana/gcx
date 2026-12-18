package onboard

import (
	"context"
	"errors"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

type stubGrafana struct{ listed int }

func (s *stubGrafana) List(context.Context) ([]gcp.ExistingDatasource, error) {
	s.listed++
	return nil, nil
}

func (*stubGrafana) Create(context.Context, gcp.DatasourceSpec) (string, error) { return "uid", nil }

func (*stubGrafana) Health(context.Context, string) (string, string, error) { return "OK", "", nil }

func TestLazyGrafanaDoesNotConnectUntilUsed(t *testing.T) {
	t.Parallel()
	loads := 0
	l := &lazyGrafana{load: func(context.Context) (gcp.Grafana, error) {
		loads++
		return &stubGrafana{}, nil
	}}
	if loads != 0 {
		t.Fatalf("connected before first use: %d loads", loads)
	}
	for range 3 {
		if _, err := l.List(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := l.Health(context.Background(), "uid"); err != nil {
		t.Fatal(err)
	}
	if loads != 1 {
		t.Errorf("loaded %d times, want once", loads)
	}
}

func TestLazyGrafanaReportsLoadError(t *testing.T) {
	t.Parallel()
	want := errors.New("no Grafana configured")
	l := &lazyGrafana{load: func(context.Context) (gcp.Grafana, error) { return nil, want }}
	if _, err := l.List(context.Background()); !errors.Is(err, want) {
		t.Errorf("List error = %v, want %v", err, want)
	}
	if _, err := l.Create(context.Background(), gcp.DatasourceSpec{}); !errors.Is(err, want) {
		t.Errorf("Create error = %v, want %v", err, want)
	}
	if _, _, err := l.Health(context.Background(), "uid"); !errors.Is(err, want) {
		t.Errorf("Health error = %v, want %v", err, want)
	}
}
