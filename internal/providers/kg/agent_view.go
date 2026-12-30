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
)

// agentView returns the rendering of value for the selected output format.
func agentView(format string, value any) any {
	if format != "agents" {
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

// agentSearchResult is SearchResult without the internal id.
type agentSearchResult struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	EntityType string            `json:"entityType,omitempty"`
	Active     bool              `json:"active,omitempty"`
	Scope      map[string]string `json:"scope,omitempty"`
	Properties map[string]any    `json:"properties,omitempty"`
	Assertion  map[string]any    `json:"assertion,omitempty"`
	// ConnectedAssertion is a list of assertion names, or the backend's object
	// when it holds no names to list.
	ConnectedAssertion any `json:"connectedAssertion,omitempty"`
}

func agentSearchResults(results []SearchResult) []agentSearchResult {
	out := make([]agentSearchResult, len(results))
	for i, r := range results {
		out[i] = agentSearchResult{
			Name:               r.Name,
			Type:               r.Type,
			EntityType:         r.EntityType,
			Active:             r.Active,
			Scope:              r.Scope,
			Properties:         agentProperties(r.Properties),
			Assertion:          agentAssertion(r.Assertion, resultType(r)),
			ConnectedAssertion: agentConnectedAssertion(r.ConnectedAssertion),
		}
	}
	return out
}

// internalProperty reports whether an entity property is backend bookkeeping.
// _expired is not: it says when a gone entity was last there.
func internalProperty(key string) bool {
	switch key {
	case "Discovered", "Updated", "_definition_source", "_domain":
		return true
	}
	return strings.HasPrefix(key, "_entity_source_")
}

func agentProperties(props map[string]any) map[string]any {
	out := maps.Clone(props)
	maps.DeleteFunc(out, func(k string, _ any) bool { return internalProperty(k) })
	return out
}

// agentAssertion drops what repeats the entity or says nothing: amend=false,
// and each assertion's entityType when it is the entity's own type.
func agentAssertion(assertion map[string]any, entityType string) map[string]any {
	out := maps.Clone(assertion)
	if out["amend"] == false {
		delete(out, "amend")
	}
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

// agentConnectedAssertion reduces the connected entities' assertions to their
// distinct names. An object with no names is returned as is, unless it only
// says amend=false.
func agentConnectedAssertion(assertion map[string]any) any {
	list, _ := assertion["assertions"].([]any)
	var names []string
	for _, item := range list {
		a, _ := item.(map[string]any)
		if name, ok := a["assertionName"].(string); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		return names
	}
	if rest := agentAssertion(assertion, ""); len(rest) > 0 {
		return rest
	}
	return nil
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
// whether it deleted any. A node or relationship is recognized by the kind, ref
// and properties fields that the query API gives it.
func stripGraphElements(value any) bool {
	changed := false
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			changed = stripGraphElements(item) || changed
		}
	case map[string]any:
		kind, _ := v["kind"].(string)
		_, hasRef := v["ref"].(string)
		props, hasProps := v["properties"].(map[string]any)
		if hasRef && hasProps && (kind == "node" || kind == "relationship") {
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

// internalGraphProperty is internalProperty plus the keys that only whole graph
// elements carry. A relationship keeps _created, which dates a new dependency;
// on a node it repeats Discovered.
func internalGraphProperty(kind, key string) bool {
	if internalProperty(key) {
		return true
	}
	if kind == "relationship" {
		return key == "_rel_source" || key == "alertBackPropagate"
	}
	return key == "_created" || key == "_scopes"
}
