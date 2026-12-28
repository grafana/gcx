package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
	sigsyaml "sigs.k8s.io/yaml"
)

// EncodeList writes page for the resolved output format. The json, yaml and
// agents formats (and --json, --jq and --json list, which resolve to them) get
// the gcx.list envelope. Every other format (table, wide, text, csv, graph)
// gets display, the value the command passes to Encode today, so human and CSV
// codecs that switch on a wrapper type keep working. A nil display means
// page.Items.
//
// The yaml envelope is written as type, schema_version, metadata, items. The
// default yaml codec sorts keys, so the envelope goes through
// [WriteListPageYAML] instead; a command that registered its own yaml codec
// keeps it and must preserve the order itself (see [IsListPage]).
func EncodeList[T any](o *Options, w io.Writer, page ListPage[T], display any) error {
	switch o.OutputFormat {
	case string(format.JSON), string(format.YAML), string(agentsFormat):
		page = page.normalized()
		if o.OutputFormat == string(format.YAML) {
			codec, err := o.Codec()
			if err != nil {
				return err
			}
			if yc, ok := codec.(*format.YAMLCodec); ok && !yc.BytesAsBase64 {
				return WriteListPageYAML(w, page)
			}
		}
		return o.Encode(w, page)
	}
	if display == nil {
		display = page.Items
	}
	return o.Encode(w, display)
}

// normalized fills the keys that must never encode as null.
func (p ListPage[T]) normalized() ListPage[T] {
	if p.Type == "" {
		p.Type = ListType
	}
	if p.SchemaVersion == "" {
		p.SchemaVersion = ListSchemaVersion
	}
	if p.Items == nil {
		p.Items = []T{}
	}
	if p.Metadata.Filters.Applied == nil {
		p.Metadata.Filters.Applied = map[string]any{}
	}
	if p.Metadata.Filters.Available == nil {
		p.Metadata.Filters.Available = []string{}
	}
	if p.Metadata.Warnings == nil {
		p.Metadata.Warnings = []string{}
	}
	if p.Metadata.Context == nil {
		p.Metadata.Context = map[string]any{}
	}
	return p
}

// WriteListPageYAML writes a [ListPage] of any item type as YAML with the
// top-level keys in the order type, schema_version, metadata, items. Each
// value is the JSON encoding converted by the same JSON-to-YAML path as the
// default yaml codec, so item keys, tags, embedded structs, marshalers and
// string contents match the JSON output exactly. Only the four top-level keys
// are ordered; keys inside a value are sorted like the default codec.
func WriteListPageYAML(w io.Writer, page any) error {
	data, err := json.Marshal(page)
	if err != nil {
		return err
	}
	var sections struct {
		Type          json.RawMessage `json:"type"`
		SchemaVersion json.RawMessage `json:"schema_version"`
		Metadata      json.RawMessage `json:"metadata"`
		Items         json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(data, &sections); err != nil {
		return err
	}
	var out strings.Builder
	for _, s := range []struct {
		key string
		raw json.RawMessage
	}{
		{"type", sections.Type},
		{"schema_version", sections.SchemaVersion},
		{"metadata", sections.Metadata},
		{"items", sections.Items},
	} {
		if s.raw == nil {
			s.raw = json.RawMessage("null")
		}
		y, err := sigsyaml.JSONToYAML(s.raw)
		if err != nil {
			return err
		}
		text := strings.TrimRight(string(y), "\n")
		if isBlockValue(s.raw) {
			out.WriteString(s.key + ":\n")
			for line := range strings.SplitSeq(text, "\n") {
				if line != "" {
					out.WriteString("  ")
				}
				out.WriteString(line + "\n")
			}
			continue
		}
		out.WriteString(s.key + ": " + text + "\n")
	}
	_, err = io.WriteString(w, out.String())
	return err
}

// isBlockValue reports whether raw is a non-empty JSON object or array, which
// YAML writes as an indented block under its key.
func isBlockValue(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || (t[0] != '{' && t[0] != '[') {
		return false
	}
	return string(t) != "{}" && string(t) != "[]"
}

// EmitListPageHint is like the package-level [EmitListPageHint] but stays
// silent under --json list, where stderr hints would be noise.
func (opts *Options) EmitListPageHint(w io.Writer, m ListMetadata, opt ListOptions) {
	if opts.JSONDiscovery {
		return
	}
	EmitListPageHint(w, m, opt)
}

// EmitListPageHint writes the stderr hint for a truncated page, derived only
// from m so the hint and the payload cannot disagree. It does nothing for a
// complete page. It goes through [EmitHint], so agent mode emits the JSONL
// hint with metadata.next as its command. opt.Hint can replace the wording.
//
// Text (TTY form; agent mode drops the trailing connective and carries next
// in the command field):
//
//	total known:    showing first N of T. Narrow with --a or --b, or see all with: <next>
//	total unknown:  showing first N; more results are available. See more with: <next>
//	hardcap:        showing N, the most gcx fetches here. Narrow with --a or --b.
//	no next:        showing first N of T.
//	zero returned:  no results returned; more results are available.
func EmitListPageHint(w io.Writer, m ListMetadata, opt ListOptions) {
	if !m.Truncated {
		return
	}
	next := ""
	if m.Next != nil {
		next = *m.Next
	}
	if opt.Hint != nil {
		if text, ok := opt.Hint(m); ok {
			EmitHint(w, text, next)
			return
		}
	}

	n := m.Counts.Returned
	narrow := ""
	if len(m.Filters.Available) > 0 {
		narrow = "Narrow with " + joinOr(m.Filters.Available)
	}

	switch {
	case m.Limits.HardCap != nil:
		base := fmt.Sprintf("showing %d, the most gcx fetches here; results were cut", n)
		conn := ". See more with"
		if narrow != "" {
			base = fmt.Sprintf("showing %d, the most gcx fetches here. %s", n, narrow)
			conn = ", or see more with"
		}
		switch {
		case next == "":
			EmitHint(w, base+".", "")
		case agent.IsAgentMode():
			EmitHint(w, base+".", next)
		default:
			// An explicit ListOptions.Next overrides the cap's "no next" rule;
			// the hint names it so it and the payload agree.
			EmitHint(w, base+conn, next)
		}
	case next != "":
		base, conn := fmt.Sprintf("showing first %d; more results are available", n), "See more with"
		if m.Counts.Total != nil {
			base, conn = fmt.Sprintf("showing first %d of %d", n, *m.Counts.Total), "See all with"
		}
		if narrow != "" {
			base += ". " + narrow
			conn = "or " + strings.ToLower(conn[:1]) + conn[1:]
			if agent.IsAgentMode() {
				EmitHint(w, base, next)
				return
			}
			EmitHint(w, base+", "+conn, next)
			return
		}
		if agent.IsAgentMode() {
			EmitHint(w, base, next)
			return
		}
		EmitHint(w, base+". "+conn, next)
	default:
		var s string
		switch {
		case n == 0:
			s = "no results returned; more results are available."
		case m.Counts.Total != nil:
			s = fmt.Sprintf("showing first %d of %d.", n, *m.Counts.Total)
		default:
			s = fmt.Sprintf("showing first %d; more results are available.", n)
		}
		if narrow != "" {
			s += " " + narrow + "."
		}
		EmitHint(w, s, "")
	}
}

// joinOr renders "--a", "--a or --b" or "--a, --b or --c".
func joinOr(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}
