package snapshot_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/dashboards/snapshot"
)

func TestSnapshotOpts_Validate(t *testing.T) {
	tests := []struct {
		name        string
		opts        snapshot.SnapshotOptsForTest
		wantErr     bool
		errContains string
		wantFrom    string
		wantTo      string
		wantWidth   int
		wantHeight  int
	}{
		{
			name:        "since with from is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "6h", From: "now-2h"},
			wantErr:     true,
			errContains: "--since is mutually exclusive",
		},
		{
			name:        "since with to is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "6h", To: "now"},
			wantErr:     true,
			errContains: "--since is mutually exclusive",
		},
		{
			name:        "since with both from and to is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "6h", From: "now-2h", To: "now"},
			wantErr:     true,
			errContains: "--since is mutually exclusive",
		},
		{
			name:        "invalid theme is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "purple"},
			wantErr:     true,
			errContains: "--theme must be",
		},
		{
			name:        "empty theme is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: ""},
			wantErr:     true,
			errContains: "--theme must be",
		},
		{
			name:       "since alone expands to from/to",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Since: "6h"},
			wantErr:    false,
			wantFrom:   "now-6h",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "since with different value",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Since: "7d"},
			wantErr:    false,
			wantFrom:   "now-7d",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "since with compound duration becomes a single-unit offset",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Since: "1h30m"},
			wantFrom:   "now-5400s",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "since in months passes through",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Since: "1M"},
			wantFrom:   "now-1M",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "since with rounding passes through",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Since: "1d/d"},
			wantFrom:   "now-1d/d",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:        "zero month since is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "0M"},
			wantErr:     true,
			errContains: "--since",
		},
		{
			name:        "since that is not a duration is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "abc"},
			wantErr:     true,
			errContains: "--since",
		},
		{
			name:        "negative since is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "-1h"},
			wantErr:     true,
			errContains: "--since",
		},
		{
			name:        "zero since is an error",
			opts:        snapshot.SnapshotOptsForTest{Theme: "dark", Since: "0s"},
			wantErr:     true,
			errContains: "--since",
		},
		{
			name:       "no flags sets full dashboard defaults (dark theme)",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark"},
			wantErr:    false,
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "light theme is valid",
			opts:       snapshot.SnapshotOptsForTest{Theme: "light"},
			wantErr:    false,
			wantWidth:  1920,
			wantHeight: -1,
		},
		{
			name:       "panel flag sets panel defaults",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", PanelID: 42},
			wantErr:    false,
			wantWidth:  800,
			wantHeight: 600,
		},
		{
			name:       "explicit width/height preserved for full dashboard",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", Width: 1000, Height: 500},
			wantErr:    false,
			wantWidth:  1000,
			wantHeight: 500,
		},
		{
			name:       "explicit width/height preserved for panel",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", PanelID: 42, Width: 400, Height: 300},
			wantErr:    false,
			wantWidth:  400,
			wantHeight: 300,
		},
		{
			name:       "from and to without since is valid",
			opts:       snapshot.SnapshotOptsForTest{Theme: "dark", From: "now-1h", To: "now"},
			wantErr:    false,
			wantFrom:   "now-1h",
			wantTo:     "now",
			wantWidth:  1920,
			wantHeight: -1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Validate() now also validates the output options; the table
			// entries construct opts directly (no BindFlags), so pin a valid
			// format to keep these cases focused on the render flags.
			tt.opts.IO.OutputFormat = "json"
			if tt.opts.Concurrency == 0 {
				tt.opts.Concurrency = 10
			}
			err := tt.opts.Validate()

			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}

			if tt.wantErr {
				if tt.errContains != "" && err != nil {
					if !strings.Contains(err.Error(), tt.errContains) {
						t.Errorf("Validate() error = %q, want it to contain %q", err.Error(), tt.errContains)
					}
				}
				return
			}

			if tt.wantFrom != "" && tt.opts.From != tt.wantFrom {
				t.Errorf("Validate() From = %q, want %q", tt.opts.From, tt.wantFrom)
			}
			if tt.wantTo != "" && tt.opts.To != tt.wantTo {
				t.Errorf("Validate() To = %q, want %q", tt.opts.To, tt.wantTo)
			}
			if tt.wantWidth != 0 && tt.opts.Width != tt.wantWidth {
				t.Errorf("Validate() Width = %d, want %d", tt.opts.Width, tt.wantWidth)
			}
			if tt.wantHeight != 0 && tt.opts.Height != tt.wantHeight {
				t.Errorf("Validate() Height = %d, want %d", tt.opts.Height, tt.wantHeight)
			}
		})
	}
}

func TestSnapshotOpts_Validate_InvalidConcurrency(t *testing.T) {
	for _, c := range []int{0, -1} {
		opts := snapshot.SnapshotOptsForTest{Theme: "dark", Concurrency: c}
		opts.IO.OutputFormat = "json"

		err := opts.Validate()

		var usageErr *gcxerrors.UsageError
		if !errors.As(err, &usageErr) {
			t.Fatalf("Concurrency=%d: Validate() error = %v, want *gcxerrors.UsageError", c, err)
		}
		if !strings.Contains(usageErr.Message, "--concurrency must be at least 1") {
			t.Errorf("Concurrency=%d: message = %q", c, usageErr.Message)
		}
	}
}

func TestSnapshotOpts_ValidateSinceErrorsAreUsageErrors(t *testing.T) {
	for _, since := range []string{"abc", "-1h", "0s", "0M", "1h/d"} {
		t.Run(since, func(t *testing.T) {
			err := (&snapshot.SnapshotOptsForTest{Theme: "dark", Since: since}).Validate()
			if _, ok := errors.AsType[*gcxerrors.UsageError](err); !ok {
				t.Fatalf("Validate() error = %v, want a *gcxerrors.UsageError", err)
			}
		})
	}
}
