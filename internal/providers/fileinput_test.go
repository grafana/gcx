package providers_test

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/grafana/gcx/internal/providers"
)

type Schedule struct {
	Name     string `json:"name"`
	Type     any    `json:"type,omitempty"`
	TimeZone string `json:"time_zone,omitempty"`
	Spec     any    `json:"spec,omitempty"`
}

func TestReadFileOrStdin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		want    Schedule
		wantErr string
	}{
		{
			name: "bare object",
			input: `name: my schedule
type: 2
time_zone: Europe/Amsterdam
`,
			want: Schedule{Name: "my schedule", Type: float64(2), TimeZone: "Europe/Amsterdam"},
		},
		{
			name: "kubernetes envelope",
			input: `apiVersion: oncall.ext.grafana.app/v1alpha1
kind: Schedule
metadata:
  name: probe
spec:
  name: my schedule
  type: 2
  time_zone: Europe/Amsterdam
`,
			want: Schedule{Name: "my schedule", Type: float64(2), TimeZone: "Europe/Amsterdam"},
		},
		{
			name:  "json envelope",
			input: `{"apiVersion":"oncall.ext.grafana.app/v1alpha1","kind":"Schedule","spec":{"name":"my schedule","type":"web"}}`,
			want:  Schedule{Name: "my schedule", Type: "web"},
		},
		{
			name: "envelope without kind or apiVersion keeps the whole document",
			input: `name: my schedule
spec:
  name: inner
`,
			want: Schedule{Name: "my schedule", Spec: map[string]any{"name": "inner"}},
		},
		{
			name: "envelope with a null spec is rejected, and the error names the source",
			input: `kind: Schedule
spec: null
`,
			wantErr: "stdin: the document sets apiVersion or kind, but it carries no object-valued spec field",
		},
		{
			name: "envelope with a non-object spec is rejected",
			input: `kind: Schedule
spec: plain
`,
			wantErr: "carries no object-valued spec field",
		},
		{
			name: "envelope with an empty spec is rejected",
			input: `apiVersion: oncall.ext.grafana.app/v1alpha1
kind: Schedule
spec: {}
`,
			wantErr: "carries no object-valued spec field",
		},
		{
			name: "envelope with no spec key is rejected",
			input: `apiVersion: oncall.ext.grafana.app/v1alpha1
kind: Schedule
metadata:
  name: probe
`,
			wantErr: "carries no object-valued spec field",
		},
		{
			name: "envelope with a kind that does not match the target is rejected",
			input: `apiVersion: oncall.ext.grafana.app/v1alpha1
kind: Shift
spec:
  name: my shift
`,
			wantErr: `stdin: the document declares kind "Shift", but this command reads a "Schedule"`,
		},
		{
			name: "a kind that differs only in case is accepted",
			input: `apiVersion: oncall.ext.grafana.app/v1alpha1
kind: schedule
spec:
  name: my schedule
`,
			want: Schedule{Name: "my schedule"},
		},
		{
			name: "a Grafana alert provisioning file is rejected by its own message",
			input: `apiVersion: 1
contactPoints:
  - orgId: 1
    name: my-contact-point
`,
			wantErr: "stdin: the document is a Grafana alert provisioning file, because apiVersion holds the number 1",
		},
		{
			name:    "empty input",
			input:   "   \n",
			wantErr: "input is empty",
		},
		{
			name:    "malformed input",
			input:   "name: [unterminated",
			wantErr: "failed to parse input",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var got Schedule
			err := providers.ReadFileOrStdin("-", strings.NewReader(tt.input), &got)

			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ReadFileOrStdin() error = nil, want %q", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ReadFileOrStdin() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}

			if err != nil {
				t.Fatalf("ReadFileOrStdin() error = %v, want nil", err)
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ReadFileOrStdin() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestReadFileOrStdinStrict(t *testing.T) {
	t.Parallel()

	for name, input := range map[string]string{
		"top-level key": "name: my schedule\ntime_zon: UTC\n",
		"envelope spec": "kind: Schedule\nspec:\n  name: my schedule\n  time_zon: UTC\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var loose Schedule
			if err := providers.ReadFileOrStdin("-", strings.NewReader(input), &loose); err != nil {
				t.Fatalf("ReadFileOrStdin: %v", err)
			}
			var strict Schedule
			err := providers.ReadFileOrStdinStrict("-", strings.NewReader(input), &strict)
			if err == nil || !strings.Contains(err.Error(), `unknown field "time_zon"`) {
				t.Fatalf("ReadFileOrStdinStrict error = %v, want unknown field time_zon", err)
			}
		})
	}
}
