package flow_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/gcx/internal/datasources/onboard/flow"
)

func TestRollbackRunsInReverseAndContinuesPastFailures(t *testing.T) {
	t.Parallel()
	var order []string
	var r flow.Rollback
	r.Add("first", func(context.Context) error { order = append(order, "first"); return nil })
	r.Add("second", func(context.Context) error {
		order = append(order, "second")
		return errors.New("denied client_secret=fake-secret-value")
	})
	r.Add("third", func(context.Context) error { order = append(order, "third"); return nil })
	if r.Len() != 3 {
		t.Fatalf("Len = %d", r.Len())
	}
	failed := r.Run(context.Background())
	if !slices.Equal(order, []string{"third", "second", "first"}) {
		t.Errorf("order = %v", order)
	}
	if len(failed) != 1 || !strings.Contains(failed[0], "second") || strings.Contains(failed[0], "fake-secret-value") {
		t.Errorf("failures should name the step and hide secrets: %v", failed)
	}
	if r.Len() != 0 {
		t.Error("Run must clear the steps so it is not repeated")
	}
}

func TestRollbackCommitDropsSteps(t *testing.T) {
	t.Parallel()
	called := false
	var r flow.Rollback
	r.Add("x", func(context.Context) error { called = true; return nil })
	r.Commit()
	if failed := r.Run(context.Background()); len(failed) != 0 || called {
		t.Errorf("a committed rollback must do nothing (failed %v, called %v)", failed, called)
	}
}
