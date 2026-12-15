package output

import (
	"fmt"
	"io"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
)

// EncodeList writes page for the resolved output format. The json, yaml and
// agents formats (and --json, --jq and --json list, which resolve to them) get
// the gcx.list envelope. Every other format (table, wide, text, csv, graph)
// gets display, the value the command passes to Encode today, so human and CSV
// codecs that switch on a wrapper type keep working. A nil display means
// page.Items.
//
// The yaml envelope is written as type, schema_version, metadata, items. The
// default yaml codec sorts keys, so it is replaced by the ordered codec for
// the envelope; a command that registered its own yaml codec keeps it and must
// preserve the order itself (see [IsListPage]).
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
				return format.NewOrderedYAMLCodec().Encode(w, page)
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
	return p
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
		if narrow != "" {
			EmitHint(w, fmt.Sprintf("showing %d, the most gcx fetches here. %s.", n, narrow), "")
		} else {
			EmitHint(w, fmt.Sprintf("showing %d, the most gcx fetches here; results were cut.", n), "")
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
