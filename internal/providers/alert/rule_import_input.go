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

func decodeRuleImportDocuments(data []byte) ([]ruleImportDocument, error) {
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
	var documents []ruleImportDocument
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
		doc := ruleImportDocument{index: index}
		if err := doc.decodeYAML(root); err != nil {
			return nil, fmt.Errorf("document %d: %w", index, err)
		}
		documents = append(documents, doc)
	}
	if len(documents) == 0 {
		return nil, errors.New("rule import input has no non-empty documents")
	}
	return documents, nil
}

func (in *ruleImportInput) decodeYAML(root *yaml.Node) error {
	if err := prepareRuleImportYAML(root, "$"); err != nil {
		return err
	}
	var value any
	if err := root.Decode(&value); err != nil {
		return fmt.Errorf("decode YAML: %w", err)
	}
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("convert YAML values to JSON: %w", err)
	}
	return in.UnmarshalJSON(data)
}

// prepareRuleImportYAML preserves key text before scalar resolution and checks
// each mapping before yaml.v3 resolves aliases and applies merge overrides.
func prepareRuleImportYAML(node *yaml.Node, path string) error {
	switch node.Kind {
	case yaml.ScalarNode:
		// Keep timestamp-like strings as text, as the shared YAML-to-JSON reader does.
		if node.ShortTag() == "!!timestamp" {
			node.Tag = "!!str"
		}
	case yaml.MappingNode:
		seen := make(map[string]bool, len(node.Content)/2)
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			resolved := key
			if key.Kind == yaml.AliasNode {
				resolved = key.Alias
			}
			if resolved.Kind != yaml.ScalarNode {
				return fmt.Errorf("mapping key at %s must be a scalar", path)
			}
			name := resolved.Value
			if seen[name] {
				return fmt.Errorf("duplicate key %q at %s", name, path)
			}
			seen[name] = true
			if key.ShortTag() != "!!merge" {
				// Copy the key: an alias may also use the original scalar as a value.
				stringKey := *resolved
				stringKey.Tag = "!!str"
				node.Content[i] = new(stringKey)
			}
			if err := prepareRuleImportYAML(node.Content[i+1], fmt.Sprintf("%s[%q]", path, name)); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for i, child := range node.Content {
			if err := prepareRuleImportYAML(child, fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (in *ruleImportInput) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("rule import input must be an object: %w", err)
	}
	if fields == nil {
		return errors.New("rule import input must be an object")
	}
	// A single groups key is a wrapper, even if its list is empty.
	if groups, ok := fields["groups"]; len(fields) == 1 && ok {
		var err error
		in.Groups, err = decodeRuleImportGroupList(groups, `groups wrapper at $["groups"]`)
		return err
	}
	if ruleImportGroupHasStringName(fields) {
		if err := validateRuleImportGroupFields(fields, "$"); err != nil {
			return err
		}
		var group RulerRuleGroup
		if err := json.Unmarshal(data, &group); err != nil {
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
	var fields []map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, fmt.Errorf("%s must contain a list of rule groups with name and rules", path)
	}
	for i, group := range fields {
		groupPath := fmt.Sprintf("%s[%d]", path, i)
		if err := validateRuleImportGroupFields(group, groupPath); err != nil {
			return nil, err
		}
	}
	var groups []RulerRuleGroup
	if err := json.Unmarshal(data, &groups); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return groups, nil
}

func ruleImportGroupHasStringName(fields map[string]json.RawMessage) bool {
	// A namespace map's value at "name", if present, must be a list instead.
	var name *string
	return json.Unmarshal(fields["name"], &name) == nil && name != nil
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
				if prior := seen[name][group.Name]; prior != 0 && prior != doc.index {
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
