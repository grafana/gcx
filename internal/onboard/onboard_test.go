package onboard_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/onboard"
)

func TestEnsureUniqueName(t *testing.T) {
	tests := []struct {
		name string
		base string
		used map[string]bool
		want string
	}{
		{name: "free", base: "gcx-azure-monitor", used: nil, want: "gcx-azure-monitor"},
		{name: "first taken", base: "gcx-azure-monitor", used: map[string]bool{"gcx-azure-monitor": true}, want: "gcx-azure-monitor-2"},
		{
			name: "first two taken",
			base: "gcx-adx",
			used: map[string]bool{"gcx-adx": true, "gcx-adx-2": true},
			want: "gcx-adx-3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := onboard.EnsureUniqueName(tt.base, func(n string) (bool, error) {
				return tt.used[n], nil
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEnsureUniqueName_PropagatesError(t *testing.T) {
	want := errors.New("boom")
	_, err := onboard.EnsureUniqueName("x", func(string) (bool, error) { return false, want })
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestRollback_RunsInReverseOrder(t *testing.T) {
	var order []string
	rb := &onboard.Rollback{}
	rb.Add("first", func(context.Context) error { order = append(order, "first"); return nil })
	rb.Add("second", func(context.Context) error { order = append(order, "second"); return nil })
	rb.Add("third", func(context.Context) error { order = append(order, "third"); return nil })

	rb.Run(context.Background(), nil, nil)

	want := []string{"third", "second", "first"}
	if len(order) != len(want) {
		t.Fatalf("got %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("got %v, want %v", order, want)
		}
	}
}

func TestRollback_DescriptionsAreInRevertOrder(t *testing.T) {
	rb := &onboard.Rollback{}
	rb.Add("first", func(context.Context) error { return nil })
	rb.Add("second", func(context.Context) error { return nil })
	rb.Add("third", func(context.Context) error { return nil })

	got := rb.Descriptions()
	want := []string{"third", "second", "first"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}

func TestRollback_ContinuesAfterFailingStep(t *testing.T) {
	var ran int
	rb := &onboard.Rollback{}
	rb.Add("ok-1", func(context.Context) error { ran++; return nil })
	rb.Add("fail", func(context.Context) error { return errors.New("nope") })
	rb.Add("ok-2", func(context.Context) error { ran++; return nil })

	rb.Run(context.Background(), nil, nil)

	if ran != 2 {
		t.Fatalf("expected both non-failing steps to run, got %d", ran)
	}
}

func TestRollback_RunsStepsAfterCallerContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // simulates Ctrl-C before the revert starts

	var ran []string
	rb := &onboard.Rollback{}
	rb.Add("first", func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ran = append(ran, "first")
		return nil
	})
	rb.Add("second", func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ran = append(ran, "second")
		return nil
	})

	if failed := rb.Run(ctx, nil, nil); failed != 0 {
		t.Fatalf("failed = %d, want 0; a cancelled caller context must not fail the undo steps", failed)
	}
	if want := []string{"second", "first"}; !slices.Equal(ran, want) {
		t.Fatalf("ran %v, want %v", ran, want)
	}
}

func TestRollback_UndoStepsKeepContextValues(t *testing.T) {
	type key struct{}
	ctx := context.WithValue(context.Background(), key{}, "kept")

	var got any
	rb := &onboard.Rollback{}
	rb.Add("check", func(ctx context.Context) error { got = ctx.Value(key{}); return nil })
	rb.Run(ctx, nil, nil)

	if got != "kept" {
		t.Fatalf("context value = %v, want kept", got)
	}
}

func TestRollback_UndoStepsHaveADeadline(t *testing.T) {
	var hasDeadline bool
	rb := &onboard.Rollback{}
	rb.Add("check", func(ctx context.Context) error { _, hasDeadline = ctx.Deadline(); return nil })
	rb.Run(context.Background(), nil, nil)

	if !hasDeadline {
		t.Fatal("each undo step must run with a timeout")
	}
}

func TestRollback_ReportsFailedStepsAndSaysSo(t *testing.T) {
	tests := []struct {
		name       string
		failSteps  []bool
		wantFailed int
		wantLast   string
	}{
		{"all succeed", []bool{false, false}, 0, "Revert complete."},
		{"one fails", []bool{false, true}, 1, "Revert finished with 1 of 2 step(s) failed; some artifacts were left behind."},
		{"all fail", []bool{true, true, true}, 3, "Revert finished with 3 of 3 step(s) failed; some artifacts were left behind."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rb := &onboard.Rollback{}
			for i, fail := range tc.failSteps {
				rb.Add(fmt.Sprintf("step-%d", i), func(context.Context) error {
					if fail {
						return errors.New("nope")
					}
					return nil
				})
			}

			var out bytes.Buffer
			if failed := rb.Run(context.Background(), nil, &out); failed != tc.wantFailed {
				t.Fatalf("failed = %d, want %d", failed, tc.wantFailed)
			}
			lines := strings.Split(strings.TrimSpace(out.String()), "\n")
			if got := lines[len(lines)-1]; got != tc.wantLast {
				t.Fatalf("last line = %q, want %q", got, tc.wantLast)
			}
			if tc.wantFailed > 0 && strings.Contains(out.String(), "Revert complete.") {
				t.Fatalf("must not claim completion when steps failed:\n%s", out.String())
			}
		})
	}
}

func TestRollback_EmptyReturnsZeroAndPrintsNothing(t *testing.T) {
	var out bytes.Buffer
	if failed := (&onboard.Rollback{}).Run(context.Background(), nil, &out); failed != 0 || out.Len() != 0 {
		t.Fatalf("failed = %d, output %q; want 0 and no output", failed, out.String())
	}
}
