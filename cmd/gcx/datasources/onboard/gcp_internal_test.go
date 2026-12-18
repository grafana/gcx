package onboard

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/gcp"
)

func TestNewConfirm(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		yes         bool
		interactive bool
		input       string
		want        bool
		wantPrompt  bool
	}{
		{name: "yes flag applies without prompting", yes: true, want: true},
		{name: "no terminal never applies", interactive: false, input: "y\n", want: false},
		{name: "person answers y", interactive: true, input: "y\n", want: true, wantPrompt: true},
		{name: "answer is case and space insensitive", interactive: true, input: " Y \n", want: true, wantPrompt: true},
		{name: "person answers n", interactive: true, input: "n\n", want: false, wantPrompt: true},
		{name: "any other answer declines", interactive: true, input: "yes please\n", want: false, wantPrompt: true},
		{name: "closed input declines", interactive: true, input: "", want: false, wantPrompt: true},
		{name: "answer without newline is read", interactive: true, input: "y", want: true, wantPrompt: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			confirm := newConfirm(tt.yes, func() bool { return tt.interactive }, strings.NewReader(tt.input), &out)
			got, err := confirm(gcp.Plan{})
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("confirm = %v, want %v", got, tt.want)
			}
			if prompted := out.Len() > 0; prompted != tt.wantPrompt {
				t.Errorf("prompted = %v, want %v", prompted, tt.wantPrompt)
			}
		})
	}
}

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
