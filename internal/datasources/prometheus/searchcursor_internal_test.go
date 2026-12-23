package prometheus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestModifySearchCursors_ConcurrentWritersKeepEachOthersCursors proves the
// lock and the read under it: writers of other keys do not lose a saved
// cursor, and do not bring back a deleted one.
func TestModifySearchCursors_ConcurrentWritersKeepEachOthersCursors(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	deleted := searchCursorKey{Datasource: "deleted"}
	_, err := saveSearchCursor(ctx, deleted, savedSearchCursor{Cursor: "d1"}, "")
	require.NoError(t, err)

	// A writer can wait for the lock longer than its timeout under this
	// load. It then tries again, as a user runs the search again.
	retry := func(write func() (bool, error)) error {
		for {
			_, err := write()
			if !errors.Is(err, context.DeadlineExceeded) {
				return err
			}
		}
	}
	const writers, saves = 8, 20
	var wg sync.WaitGroup
	errs := make(chan error, writers*saves+1)
	wg.Go(func() {
		errs <- retry(func() (bool, error) { return deleteSearchCursor(ctx, deleted, "d1") })
	})
	for w := range writers {
		wg.Go(func() {
			key := searchCursorKey{Datasource: fmt.Sprint("ds", w)}
			for s := range saves {
				errs <- retry(func() (bool, error) {
					return saveSearchCursor(ctx, key, savedSearchCursor{Cursor: fmt.Sprint("c", s)}, "")
				})
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	for w := range writers {
		saved, ok, err := loadSearchCursor(searchCursorKey{Datasource: fmt.Sprint("ds", w)})
		require.NoError(t, err)
		require.True(t, ok, w)
		assert.Equal(t, fmt.Sprint("c", saves-1), saved.Cursor, w)
	}
	_, ok, err := loadSearchCursor(deleted)
	require.NoError(t, err)
	assert.False(t, ok, "a writer of another key does not bring back the deleted cursor")
}

// TestSaveSearchCursor_IfCursor proves a save for a page of --next replaces
// only the cursor that the page continued.
func TestSaveSearchCursor_IfCursor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}

	_, err := saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c1"}, "c0")
	require.ErrorIs(t, err, errSearchCursorChanged, "no saved cursor is not the cursor the page continued")
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c1"}, "")
	require.NoError(t, err)
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c2"}, "c1")
	require.NoError(t, err)
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c3"}, "c1")
	require.ErrorIs(t, err, errSearchCursorChanged)

	saved, ok, err := loadSearchCursor(key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "c2", saved.Cursor)
}
