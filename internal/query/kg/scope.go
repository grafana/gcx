package kg

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ScopeLabels holds an entity's scope dimensions (env, site, namespace, ...).
// The KG API does not guarantee string values: a number such as a numeric
// env also occurs. ScopeLabels keeps every value as text, so one odd entity
// does not fail the whole response.
type ScopeLabels map[string]string

// UnmarshalJSON keeps string values as they are and stores any other value
// as its JSON text ("1", "true", `{"a":1}`). It drops null values.
func (s *ScopeLabels) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("scope: %w", err)
	}
	out := make(ScopeLabels, len(raw))
	for k, v := range raw {
		v = bytes.TrimSpace(v)
		switch {
		case bytes.Equal(v, []byte("null")):
			continue
		case len(v) > 0 && v[0] == '"':
			var str string
			if err := json.Unmarshal(v, &str); err != nil {
				return fmt.Errorf("scope %q: %w", k, err)
			}
			out[k] = str
		default:
			var buf bytes.Buffer
			if err := json.Compact(&buf, v); err != nil {
				return fmt.Errorf("scope %q: %w", k, err)
			}
			out[k] = buf.String()
		}
	}
	*s = out
	return nil
}
