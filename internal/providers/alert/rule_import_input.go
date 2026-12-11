package alert

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/prometheus/common/model"
	"gopkg.in/yaml.v3"
)

// ruleImportInput is one document in either the implicit-namespace or the namespace-map shape.
type ruleImportInput struct {
	Groups     []RulerRuleGroup
	Namespaces map[string][]RulerRuleGroup
}

type ruleImportDocument struct {
	ruleImportInput

	index int
}

// Match the 10 MiB cap used with httputils.ReadResponseBody by the datasource client.
const ruleImportFileLimit = 10 << 20

func decodeRuleImportDocuments(data []byte, limit int64) ([]ruleImportDocument, error) {
	if json.Valid(data) {
		// The JSON decoder checks keys using their decoded text and reports a JSON pointer.
		value, err := jsontext.NewDecoder(bytes.NewReader(data)).ReadValue()
		var doc ruleImportDocument
		doc.index = 1
		if err == nil {
			err = doc.UnmarshalJSON(value)
		}
		if err != nil {
			return nil, fmt.Errorf("document 1: %w", err)
		}
		return []ruleImportDocument{doc}, nil
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	type yamlDocument struct {
		root  *yaml.Node
		index int
	}
	var roots []yamlDocument
	remaining := limit
	for index := 1; ; index++ {
		var node yaml.Node
		err := decoder.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("document %d: %w", index, err)
		}
		root := node.Content[0]
		if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" && root.Value == "" && root.Style == 0 {
			continue // An empty document, not an explicit null value.
		}
		budget := ruleImportYAMLBudget{remaining: remaining, limit: limit, anchors: make(map[*yaml.Node]int64)}
		if err := budget.check(root); err != nil {
			return nil, fmt.Errorf("document %d: %w", index, err)
		}
		remaining = budget.remaining
		roots = append(roots, yamlDocument{root: root, index: index})
	}
	if len(roots) == 0 {
		return nil, errors.New("rule import input has no non-empty documents")
	}

	documents := make([]ruleImportDocument, 0, len(roots))
	for _, entry := range roots {
		doc := ruleImportDocument{index: entry.index}
		if err := doc.decodeYAML(entry.root); err != nil {
			return nil, fmt.Errorf("document %d: %w", entry.index, err)
		}
		documents = append(documents, doc)
	}
	return documents, nil
}

func (in *ruleImportInput) decodeYAML(root *yaml.Node) error {
	if err := prepareRuleImportYAML(root, nil); err != nil {
		return err
	}
	var value any
	if err := root.Decode(&value); err != nil {
		return fmt.Errorf("decode YAML: %w", err)
	}
	if err := preserveRuleImportYAMLDurations(root, value); err != nil {
		return err
	}
	restoreRuleImportYAMLKeys(value)
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("convert YAML values to JSON: %w", err)
	}
	return in.UnmarshalJSON(data)
}

// prepareRuleImportYAML preserves key text before scalar resolution and checks
// each mapping before yaml.v3 resolves aliases and applies merge overrides.
func prepareRuleImportYAML(node *yaml.Node, path []any) error {
	switch node.Kind {
	case yaml.MappingNode:
		seen := make(map[string]bool, len(node.Content)/2)
		seenMerge := false
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			resolved := key
			if key.Kind == yaml.AliasNode {
				resolved = key.Alias
			}
			if resolved.Kind != yaml.ScalarNode {
				return fmt.Errorf("mapping key at %s must be a scalar", ruleImportYAMLPath(path))
			}
			name := resolved.Value
			if key.Kind == yaml.ScalarNode && name == "<<" && (key.ShortTag() == "!!merge" || key.Tag == "!") {
				if seenMerge {
					return fmt.Errorf("duplicate merge key %q at %s", name, ruleImportYAMLPath(path))
				}
				seenMerge = true
			} else {
				if seen[name] {
					return fmt.Errorf("duplicate key %q at %s", name, ruleImportYAMLPath(path))
				}
				seen[name] = true
				// Prefix literal keys so yaml.v3 does not compare a literal << to
				// the directive during duplicate detection or merge processing.
				stringKey := *resolved
				stringKey.Tag = "!!str"
				if name == "<<" || strings.HasPrefix(name, ruleImportYAMLKeyPrefix) {
					stringKey.Value = ruleImportYAMLKeyPrefix + name
				}
				node.Content[i] = new(stringKey)
			}
			if err := prepareRuleImportYAML(node.Content[i+1], append(path, name)); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, child := range node.Content {
			if err := prepareRuleImportYAML(child, append(path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func ruleImportYAMLPath(path []any) string {
	var result strings.Builder
	result.WriteByte('$')
	for _, part := range path {
		if key, ok := part.(string); ok {
			fmt.Fprintf(&result, "[%q]", key)
		} else {
			fmt.Fprintf(&result, "[%d]", part)
		}
	}
	return result.String()
}

func (in *ruleImportInput) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("rule import input must be an object: %w", err)
	}
	if fields == nil {
		return errors.New("rule import input must be an object")
	}
	if len(fields) == 0 {
		return errors.New("rule import input has no rule groups")
	}
	// A single groups key is a wrapper, even if its list is empty.
	if groups, ok := fields["groups"]; len(fields) == 1 && ok {
		var err error
		in.Groups, err = decodeRuleImportGroupList(groups, `groups wrapper at $["groups"]`)
		if err == nil && len(in.Groups) == 0 {
			return errors.New("groups wrapper has no rule groups")
		}
		return err
	}
	if ruleImportGroupHasStringName(fields) {
		group, err := decodeRuleImportGroup(data, fields, "$")
		if err != nil {
			return err
		}
		in.Groups = []RulerRuleGroup{group}
		return nil
	}
	in.Namespaces = make(map[string][]RulerRuleGroup, len(fields))
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		path := fmt.Sprintf("namespace %q at $[%q]", name, name)
		groups, err := decodeRuleImportGroupList(fields[name], path)
		if err != nil {
			return err
		}
		in.Namespaces[name] = groups
	}
	for _, name := range slices.Sorted(maps.Keys(in.Namespaces)) {
		if name == "" {
			return errors.New("rule import namespace must not be empty")
		}
		if len(in.Namespaces[name]) == 0 {
			return fmt.Errorf("namespace %q has no rule groups", name)
		}
	}
	return nil
}

func decodeRuleImportGroupList(data json.RawMessage, path string) ([]RulerRuleGroup, error) {
	var rawGroups []json.RawMessage
	const listError = "%s must contain a list of rule groups with name and rules"
	if err := json.Unmarshal(data, &rawGroups); err != nil || rawGroups == nil {
		return nil, fmt.Errorf(listError, path)
	}
	// Check the shape of the entire list before validating any group fields.
	groupFields := make([]map[string]json.RawMessage, len(rawGroups))
	for i, raw := range rawGroups {
		if err := json.Unmarshal(raw, &groupFields[i]); err != nil {
			return nil, fmt.Errorf(listError, path)
		}
	}
	groups := make([]RulerRuleGroup, 0, len(rawGroups))
	for i, raw := range rawGroups {
		group, err := decodeRuleImportGroup(raw, groupFields[i], fmt.Sprintf("%s[%d]", path, i))
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, nil
}

func ruleImportGroupHasStringName(fields map[string]json.RawMessage) bool {
	// A namespace map's value at "name", if present, must be a list instead.
	var name *string
	return json.Unmarshal(fields["name"], &name) == nil && name != nil
}

func decodeRuleImportGroup(data []byte, fields map[string]json.RawMessage, path string) (RulerRuleGroup, error) {
	if err := validateRuleImportGroupFields(fields, path); err != nil {
		return RulerRuleGroup{}, err
	}
	// Decode the original bytes instead of re-encoding raw fields, which can
	// grow through JSON escaping. Only the import duration fields need adapters.
	var wire struct {
		RulerRuleGroup

		Interval    ruleImportDuration `json:"interval"`
		QueryOffset ruleImportDuration `json:"query_offset"`
		Rules       []struct {
			RulerRule

			For           ruleImportDuration `json:"for"`
			KeepFiringFor ruleImportDuration `json:"keep_firing_for"`
		} `json:"rules"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return RulerRuleGroup{}, fmt.Errorf("%s: %w", path, err)
	}
	group := wire.RulerRuleGroup
	group.Interval, group.QueryOffset = string(wire.Interval), string(wire.QueryOffset)
	group.Rules = make([]RulerRule, len(wire.Rules))
	for i, rule := range wire.Rules {
		group.Rules[i] = rule.RulerRule
		group.Rules[i].For, group.Rules[i].KeepFiringFor = string(rule.For), string(rule.KeepFiringFor)
	}
	return group, nil
}

type ruleImportDuration string

func (d *ruleImportDuration) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("0")) {
		*d = "0"
		return nil
	}
	return json.Unmarshal(data, (*string)(d))
}

func validateRuleImportGroupFields(fields map[string]json.RawMessage, path string) error {
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		switch key {
		case "name", "rules", "interval", "query_offset", "limit", "labels",
			"source_tenants", "evaluation_delay", "align_evaluation_time_on_interval":
		default:
			return fmt.Errorf("unexpected field %q at %s", key, path)
		}
	}
	if !ruleImportGroupHasStringName(fields) {
		return fmt.Errorf("%s must be a rule group with a string name", path)
	}
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal(fields["rules"], &rules); err != nil || rules == nil {
		return fmt.Errorf("%s must contain a list of rules", path)
	}
	if err := validateRuleImportDurations(fields, path, "interval", "query_offset"); err != nil {
		return err
	}
	for i, rule := range rules {
		rulePath := fmt.Sprintf("%s[\"rules\"][%d]", path, i)
		for _, key := range slices.Sorted(maps.Keys(rule)) {
			switch key {
			case "alert", "record", "expr", "for", "keep_firing_for", "labels", "annotations":
			default:
				return fmt.Errorf("unexpected field %q at %s", key, rulePath)
			}
		}
		if _, ok := rule["expr"]; !ok {
			return fmt.Errorf("%s must be a rule with an expr field", rulePath)
		}
		if err := validateRuleImportDurations(rule, rulePath, "for", "keep_firing_for"); err != nil {
			return err
		}
	}
	return nil
}

func validateRuleImportDurations(fields map[string]json.RawMessage, path string, names ...string) error {
	for _, name := range names {
		raw := fields[name]
		if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
			continue
		}
		var text string
		switch raw[0] {
		case '"':
			if err := json.Unmarshal(raw, &text); err != nil {
				return fmt.Errorf("invalid %s at %s[%q]: %w", name, path, name, err)
			}
		case '{', '[':
			return fmt.Errorf("invalid %s at %s[%q]: expected a duration scalar", name, path, name)
		default:
			text = string(raw)
		}
		if _, err := model.ParseDuration(text); err != nil {
			return fmt.Errorf("invalid %s %q at %s[%q]: %w", name, text, path, name, err)
		}
	}
	return nil
}

type ruleImportSelection struct {
	namespaces map[string][]RulerRuleGroup
	// origins mirrors namespaces for file input. Datasource input has no document indexes.
	origins map[string][]int
}

func mergeRuleImportDocuments(documents []ruleImportDocument, namespace string) (ruleImportSelection, error) {
	first := documents[0]
	implicit := first.Namespaces == nil
	selection := ruleImportSelection{namespaces: make(map[string][]RulerRuleGroup), origins: make(map[string][]int)}
	seen := make(map[string]map[string]int)
	for _, doc := range documents {
		if (doc.Namespaces == nil) != implicit {
			return ruleImportSelection{}, fmt.Errorf("document %d and document %d have different rule import shapes", first.index, doc.index)
		}
		namespaces := doc.Namespaces
		if implicit {
			namespaces = map[string][]RulerRuleGroup{namespace: doc.Groups}
		}
		for _, name := range slices.Sorted(maps.Keys(namespaces)) {
			groups := namespaces[name]
			if seen[name] == nil {
				seen[name] = make(map[string]int, len(groups))
			}
			for _, group := range groups {
				if prior := seen[name][group.Name]; prior != 0 {
					if prior == doc.index {
						return ruleImportSelection{}, fmt.Errorf("document %d: namespace %q has duplicate rule group %q", doc.index, name, group.Name)
					}
					return ruleImportSelection{}, fmt.Errorf("namespace %q has rule group %q in both document %d and document %d", name, group.Name, prior, doc.index)
				}
				seen[name][group.Name] = doc.index
			}
			if namespace == "" || name == namespace {
				selection.namespaces[name] = append(selection.namespaces[name], groups...)
				for range groups {
					selection.origins[name] = append(selection.origins[name], doc.index)
				}
			}
		}
	}
	return selection, nil
}
