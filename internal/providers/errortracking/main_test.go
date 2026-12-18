package errortracking_test

import (
	"os"
	"testing"
)

// TestMain pins a UTF-8 locale: these tests execute the root command, whose
// PersistentPreRun detects the locale and would otherwise switch status
// symbols to ASCII under LANG=C or LC_ALL=C, breaking the "✔ ..." assertions.
func TestMain(m *testing.M) {
	os.Setenv("LC_ALL", "C.UTF-8")
	os.Exit(m.Run())
}
