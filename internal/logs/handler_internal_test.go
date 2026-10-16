package logs

import (
	"strings"
	"testing"
)

func TestPrepareStringDoesNotIntroduceEscape(t *testing.T) {
	tests := []struct{ name, input string }{
		{"literal escape", `remote says \x1b[2J`},
		{"literal escape with quotes", `"\x1b[31mfailed\x1b[0m"`},
		{"actual escape", "remote says \x1b[2J"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := prepareString(tt.input, true); strings.ContainsRune(got, ansiEsc) {
				t.Fatalf("prepared log value contains an escape byte: %q", got)
			}
		})
	}
}
