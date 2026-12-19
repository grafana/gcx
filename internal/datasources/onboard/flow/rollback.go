package flow

import (
	"context"
	"fmt"
	"slices"
)

// Rollback collects the undo steps of a multi-step change, so a failure part
// way through leaves nothing behind. Steps run in reverse order.
type Rollback struct {
	steps []rollbackStep
}

type rollbackStep struct {
	what string
	undo func(ctx context.Context) error
}

// Add registers an undo step. what names the thing being undone and appears in
// the report if the step fails.
func (r *Rollback) Add(what string, undo func(ctx context.Context) error) {
	r.steps = append(r.steps, rollbackStep{what: what, undo: undo})
}

// Len is the number of registered steps.
func (r *Rollback) Len() int { return len(r.steps) }

// Run undoes every step, last first. It does not stop at a failure: it returns
// one message per step that failed, so the person knows what to clean up by
// hand. The steps are cleared.
func (r *Rollback) Run(ctx context.Context) []string {
	var failed []string
	for _, s := range slices.Backward(r.steps) {
		if err := s.undo(ctx); err != nil {
			failed = append(failed, fmt.Sprintf("could not undo %s: %v", s.what, Redact(err.Error())))
		}
	}
	r.steps = nil
	return failed
}

// Commit drops the registered steps once the change is complete.
func (r *Rollback) Commit() { r.steps = nil }
