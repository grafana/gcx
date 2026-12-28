package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gofrs/flock"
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
	_, err := saveSearchCursor(ctx, deleted, savedSearchCursor{Cursor: "d1"}, nil)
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
		errs <- retry(func() (bool, error) { return deleteSearchCursor(ctx, deleted, &savedSearchCursor{Cursor: "d1"}) })
	})
	for w := range writers {
		wg.Go(func() {
			key := searchCursorKey{Datasource: fmt.Sprint("ds", w)}
			for s := range saves {
				errs <- retry(func() (bool, error) {
					return saveSearchCursor(ctx, key, savedSearchCursor{Cursor: fmt.Sprint("c", s)}, nil)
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

func TestWithoutUserinfo(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@example.com/grafana": "https://example.com/grafana",
		"https://user@example.com":            "https://example.com",
		"https://example.com/grafana":         "https://example.com/grafana",
		"":                                    "",
		"https://user:pw@example.com/%zz":     "",
	} {
		assert.Equal(t, want, withoutUserinfo(in), in)
	}
}

// TestSaveSearchCursor_IfCursor proves a save for a page of --next replaces
// only the cursor that the page continued.
func TestSaveSearchCursor_IfCursor(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}

	_, err := saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c1"}, &savedSearchCursor{Cursor: "c0"})
	require.ErrorIs(t, err, errSearchCursorChanged, "no saved cursor is not the cursor the page continued")
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c1"}, nil)
	require.NoError(t, err)
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c2"}, &savedSearchCursor{Cursor: "c1"})
	require.NoError(t, err)
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c3"}, &savedSearchCursor{Cursor: "c1"})
	require.ErrorIs(t, err, errSearchCursorChanged)

	saved, ok, err := loadSearchCursor(key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "c2", saved.Cursor)
}

// TestSearchCursors_IfSavedComparesTheGeneration proves a page of an older
// search does not move or delete the cursor of a restarted search that got
// the same cursor from the server.
func TestSearchCursors_IfSavedComparesTheGeneration(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}
	older := &savedSearchCursor{Cursor: "c1", Generation: "g1"}
	restarted := savedSearchCursor{Cursor: "c1", Generation: "g2"}
	_, err := saveSearchCursor(ctx, key, restarted, nil)
	require.NoError(t, err)

	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c2", Generation: "g1"}, older)
	require.ErrorIs(t, err, errSearchCursorChanged)
	_, err = deleteSearchCursor(ctx, key, older)
	require.NoError(t, err)
	saved, ok, err := loadSearchCursor(key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "g2", saved.Generation)

	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c2", Generation: "g2"}, &restarted)
	require.NoError(t, err)
	saved, ok, err = loadSearchCursor(key)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "c2", saved.Cursor)
}

// TestDeleteSearchCursor_WaitsForAWriteInProgress proves a delete that finds
// no cursor still waits for the lock: the write that holds it can save a
// cursor for the key after the delete read the file.
func TestDeleteSearchCursor_WaitsForAWriteInProgress(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}
	other := searchCursorKey{Datasource: "other"}
	_, err := saveSearchCursor(ctx, other, savedSearchCursor{Cursor: "o1"}, nil)
	require.NoError(t, err)

	lock := flock.New(testSearchCursorsPath(t) + ".lock")
	require.NoError(t, lock.Lock())
	done := make(chan error, 1)
	go func() {
		_, err := deleteSearchCursor(ctx, key, nil)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, lock.Unlock())
		t.Fatalf("the delete returned while a write held the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	// The write that holds the lock saves a cursor for key.
	data, err := json.Marshal(searchCursorFile{Cursors: []savedSearchCursor{
		{searchCursorKey: other, Cursor: "o1"},
		{searchCursorKey: key, Cursor: "c1"},
	}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(testSearchCursorsPath(t), data, 0o600))
	require.NoError(t, lock.Unlock())
	require.NoError(t, <-done)

	_, ok, err := loadSearchCursor(key)
	require.NoError(t, err)
	assert.False(t, ok, "the delete after the write deletes its cursor")
	_, ok, err = loadSearchCursor(other)
	require.NoError(t, err)
	assert.True(t, ok)
}

// TestModifySearchCursors_NothingToSaveCreatesNoFiles proves a search with
// no cursor to save creates no state files before any cursor is saved.
func TestModifySearchCursors_NothingToSaveCreatesNoFiles(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}

	_, err := deleteSearchCursor(ctx, key, nil)
	require.NoError(t, err)
	_, err = saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c2"}, &savedSearchCursor{Cursor: "c1"})
	require.ErrorIs(t, err, errSearchCursorChanged)
	for _, path := range []string{testSearchCursorsPath(t), testSearchCursorsPath(t) + ".lock"} {
		_, err := os.Stat(path)
		require.ErrorIs(t, err, os.ErrNotExist, path)
	}
}

// TestDeleteSearchCursor_WriteBetweenTheChecksTakesTheLock proves the order
// of the checks without the lock: a first write that takes the lock after
// the first check makes the delete wait for it.
func TestDeleteSearchCursor_WriteBetweenTheChecksTakesTheLock(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	ctx := context.Background()
	key := searchCursorKey{Datasource: "ds"}
	path := testSearchCursorsPath(t)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))

	lock := flock.New(path + ".lock")
	var checks int
	statSearchState = func(name string) (os.FileInfo, error) {
		info, err := os.Stat(name)
		checks++
		if checks == 1 {
			// The first write takes the lock after the first check. This
			// runs in the goroutine of the delete, so it cannot stop the test.
			if err := lock.Lock(); err != nil {
				t.Error(err)
			}
		}
		return info, err
	}
	t.Cleanup(func() { statSearchState = os.Stat })

	done := make(chan error, 1)
	go func() {
		_, err := deleteSearchCursor(ctx, key, nil)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the delete returned while the first write held the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	data, err := json.Marshal(searchCursorFile{Cursors: []savedSearchCursor{{searchCursorKey: key, Cursor: "c1"}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))
	require.NoError(t, lock.Unlock())
	require.NoError(t, <-done)

	_, ok, err := loadSearchCursor(key)
	require.NoError(t, err)
	assert.False(t, ok, "the delete after the first write deletes its cursor")
}

// TestSearchCursors_NoStateHome proves gcx does not write the cursors file
// into the working directory when the state directory is not known.
func TestSearchCursors_NoStateHome(t *testing.T) {
	for _, stateHome := range []string{"", "relative/state"} {
		t.Run(stateHome, func(t *testing.T) {
			t.Chdir(t.TempDir())
			t.Setenv("XDG_STATE_HOME", stateHome)
			t.Setenv("HOME", "")
			t.Setenv("USERPROFILE", "")
			t.Setenv("home", "")
			ctx := context.Background()
			key := searchCursorKey{Datasource: "ds"}

			_, err := saveSearchCursor(ctx, key, savedSearchCursor{Cursor: "c1"}, nil)
			require.ErrorIs(t, err, errNoStateHome)
			_, err = deleteSearchCursor(ctx, key, nil)
			require.NoError(t, err, "no cursor is saved, so there is none to delete")
			_, _, err = loadSearchCursor(key)
			require.ErrorIs(t, err, errNoStateHome)

			entries, err := os.ReadDir(".")
			require.NoError(t, err)
			assert.Empty(t, entries)
		})
	}
}

func testSearchCursorsPath(t *testing.T) string {
	t.Helper()
	path, err := searchCursorsPath()
	require.NoError(t, err)
	return path
}
