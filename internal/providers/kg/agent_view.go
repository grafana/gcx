package kg

// The agents format leaves out backend bookkeeping that no gcx command takes
// as input, because agents pay for every byte they read. -o json, -o yaml,
// --json and --jq return every field.

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	cmdio "github.com/grafana/gcx/internal/output"
)

// agentView returns the rendering of value for the selected output. A jq
// expression gets the full value, also with -o agents: a field that it names
// must not read as absent.
func agentView(opts *cmdio.Options, value any) any {
	if opts.OutputFormat != "agents" || opts.JQActive() {
		return value
	}
	switch v := value.(type) {
	case []SearchResult:
		return agentSearchResults(v)
	case *CypherSearchResponse:
		return agentCypherSearch(v)
	case *CypherQueryResponse:
		return agentCypherRows(v)
	}
	return value
}

func agentSearchResults(results []SearchResult) []SearchResult {
	out := slices.Clone(results)
	for i := range out {
		out[i].Properties = agentProperties(out[i].Properties)
		out[i].Assertion = agentAssertion(out[i].Assertion, resultType(out[i]))
		out[i].ConnectedAssertion = agentConnectedAssertion(out[i].ConnectedAssertion)
	}
	return out
}

// internalProperty reports whether an entity property is backend bookkeeping.
// Two that look like it stay: _domain is part of an entity's identity for the
// write commands, and _expired says when a gone entity was last there.
func internalProperty(key string) bool {
	switch key {
	case "Discovered", "Updated", "_definition_source":
		return true
	}
	return strings.HasPrefix(key, "_entity_source_")
}

func agentProperties(props map[string]any) map[string]any {
	out := maps.Clone(props)
	maps.DeleteFunc(out, func(k string, _ any) bool { return internalProperty(k) })
	return out
}

// agentSummary returns a copy of an assertion object without amend=false.
func agentSummary(assertion map[string]any) map[string]any {
	out := maps.Clone(assertion)
	if out["amend"] == false {
		delete(out, "amend")
	}
	return out
}

// agentAssertion also drops each assertion's entityType when it repeats the
// entity's own type.
func agentAssertion(assertion map[string]any, entityType string) map[string]any {
	out := agentSummary(assertion)
	list, ok := out["assertions"].([]any)
	if !ok {
		return out
	}
	list = slices.Clone(list)
	for i, item := range list {
		a, ok := item.(map[string]any)
		if !ok || a["entityType"] != entityType {
			continue
		}
		a = maps.Clone(a)
		delete(a, "entityType")
		list[i] = a
	}
	out["assertions"] = list
	return out
}

// agentConnectedAssertion lists the connected entities' assertions by distinct
// name, and keeps the summary severity and amend that --insight matches can
// rest on. An entry without a name is kept whole.
func agentConnectedAssertion(assertion map[string]any) map[string]any {
	out := agentSummary(assertion)
	list, ok := out["assertions"].([]any)
	if !ok {
		return out
	}
	names := make([]any, 0, len(list))
	for _, item := range list {
		a, _ := item.(map[string]any)
		name, ok := a["assertionName"].(string)
		switch {
		case !ok:
			names = append(names, item)
		case !slices.Contains(names, any(name)):
			names = append(names, name)
		}
	}
	out["assertions"] = names
	return out
}

func agentCypherSearch(resp *CypherSearchResponse) *CypherSearchResponse {
	out := *resp
	out.Entities = slices.Clone(resp.Entities)
	for i := range out.Entities {
		out.Entities[i].Properties = agentProperties(out.Entities[i].Properties)
	}
	return &out
}

// agentCypherRows strips bookkeeping from the nodes and relationships that a
// query returns whole. Values that a query projects by name are left as is.
func agentCypherRows(resp *CypherQueryResponse) *CypherQueryResponse {
	out := *resp
	out.Rows = slices.Clone(resp.Rows)
	for i, row := range out.Rows {
		out.Rows[i] = slices.Clone(row)
		for j, cell := range row {
			out.Rows[i][j] = agentCell(cell)
		}
	}
	return &out
}

// agentCell returns cell without graph bookkeeping. A cell that holds none, or
// that cannot be decoded, is returned byte for byte.
func agentCell(cell json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(cell)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return cell
	}
	dec := json.NewDecoder(bytes.NewReader(cell))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil || !stripGraphElements(value) {
		return cell
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return cell
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
}

// stripGraphElements deletes bookkeeping properties, in place, from every node
// and relationship in value, including those inside paths and lists. It reports
// whether it deleted any.
func stripGraphElements(value any) bool {
	changed := false
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			changed = stripGraphElements(item) || changed
		}
	case map[string]any:
		if kind, props, ok := graphElement(v); ok {
			before := len(props)
			maps.DeleteFunc(props, func(k string, _ any) bool { return internalGraphProperty(kind, k) })
			return len(props) != before
		}
		for _, item := range v {
			changed = stripGraphElements(item) || changed
		}
	}
	return changed
}

// graphElement recognizes a node or relationship by the whole shape that the
// query API gives it, so that a map which only resembles one is left alone.
func graphElement(v map[string]any) (string, map[string]any, bool) {
	kind, _ := v["kind"].(string)
	props, ok := v["properties"].(map[string]any)
	_, hasRef := v["ref"].(string)
	if !ok || !hasRef {
		return "", nil, false
	}
	switch kind {
	case "node":
		_, ok = v["labels"].([]any)
	case "relationship":
		_, hasStart := v["startRef"].(string)
		_, hasEnd := v["endRef"].(string)
		ok = hasStart && hasEnd
	default:
		ok = false
	}
	return kind, props, ok
}

// internalGraphProperty is internalProperty plus the keys that only whole graph
// elements carry. A relationship keeps _created, which dates a new dependency;
// a node's goes, like its Discovered.
func internalGraphProperty(kind, key string) bool {
	if internalProperty(key) {
		return true
	}
	if kind == "relationship" {
		return key == "_rel_source" || key == "alertBackPropagate"
	}
	return key == "_created" || key == "_scopes"
}
