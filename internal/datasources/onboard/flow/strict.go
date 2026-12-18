package flow

import (
	"encoding/json"
	"fmt"
	"strings"
)

// DecodeStrict decodes a plan file into v and rejects unknown fields, so a
// plan written by a newer gcx is not silently half-applied.
func DecodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("reading plan: %w", err)
	}
	return nil
}

// ShellQuote quotes s as one POSIX shell word. Plans are validated strictly, but
// quoting keeps every command safe to paste even when a pattern allows
// punctuation such as parentheses.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
