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

// agentGraphView is agentView for a graph query. A map that the query builds
// can have the exact shape of a node, and only the query text tells them apart:
// the language builds maps in RETURN only, so a brace from there on leaves the
// response whole.
func agentGraphView(opts *cmdio.Options, query string, resp *CypherQueryResponse) any {
	upper := strings.ToUpper(query)
	if i := strings.Index(upper, "RETURN"); i >= 0 && strings.Contains(upper[i:], "{") {
		return resp
	}
	return agentView(opts, resp)
}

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
// Discovered and Updated count only as the backend's numbers: a property that
// a caller sets through the write commands is a string. _domain stays, because
// it is part of an entity's identity for those commands, and so does _expired,
// which says when a gone entity was last there.
func internalProperty(key string, value any) bool {
	switch key {
	case "Discovered", "Updated":
		switch value.(type) {
		case float64, json.Number:
			return true
		}
		return false
	case "_definition_source":
		return true
	}
	return strings.HasPrefix(key, "_entity_source_")
}

func agentProperties(props map[string]any) map[string]any {
	out := maps.Clone(props)
	maps.DeleteFunc(out, internalProperty)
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

// agentConnectedAssertion groups the connected entities' assertions that
// differ only by name, and lists their distinct names. All other fields stay
// with the names: entityType says where to look next, and --insight matches a
// name and a severity on one assertion. Every group has the same shape, so one
// filter reads them all; an entry that has a names field of its own stays as is.
func agentConnectedAssertion(assertion map[string]any) map[string]any {
	out := agentSummary(assertion)
	list, ok := out["assertions"].([]any)
	if !ok {
		return out
	}
	groups := make([]map[string]any, 0, len(list))
	index := map[string]int{}
	for _, item := range list {
		a, ok := item.(map[string]any)
		if !ok {
			return out
		}
		if _, taken := a["names"]; taken {
			groups = append(groups, a)
			continue
		}
		group := maps.Clone(a)
		name, named := group["assertionName"].(string)
		if named {
			delete(group, "assertionName")
		}
		// Map keys are marshalled in order, so equal groups share a key.
		key, err := json.Marshal(group)
		if err != nil {
			return out
		}
		i, seen := index[string(key)]
		if !seen {
			i = len(groups)
			index[string(key)] = i
			group["names"] = []string{}
			groups = append(groups, group)
		}
		names, _ := groups[i]["names"].([]string)
		if named && !slices.Contains(names, name) {
			groups[i]["names"] = append(names, name)
		}
	}
	out["assertions"] = groups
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
			maps.DeleteFunc(props, func(k string, v any) bool { return internalGraphProperty(kind, k, v) })
			return len(props) != before
		}
		for _, item := range v {
			changed = stripGraphElements(item) || changed
		}
	}
	return changed
}

// graphElement recognizes a node or relationship by the exact fields that the
// query API gives it.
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
		ok = ok && len(v) == 4
	case "relationship":
		_, hasType := v["type"].(string)
		_, hasStart := v["startRef"].(string)
		_, hasEnd := v["endRef"].(string)
		ok = hasType && hasStart && hasEnd && len(v) == 6
	default:
		ok = false
	}
	return kind, props, ok
}

// internalGraphProperty reports whether a property of a whole node or
// relationship is bookkeeping. A node has an entity's properties; its _created
// stays, to tell apart the lifetimes of the elements of a path. A relationship
// keeps every property that could be a caller's own.
func internalGraphProperty(kind, key string, value any) bool {
	if kind == "relationship" {
		return key == "_rel_source" || (key == "alertBackPropagate" && value == false)
	}
	return internalProperty(key, value)
}
