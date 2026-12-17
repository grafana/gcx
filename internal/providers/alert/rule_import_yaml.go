package alert

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"gopkg.in/yaml.v3"
)

const ruleImportYAMLKeyPrefix = "\x00"

// ruleImportYAMLBudget bounds the compact JSON size before yaml.v3 expands the
// graph. It also charges merge entries even if they will be overridden.
type ruleImportYAMLBudget struct {
	remaining int64
	limit     int64
	anchors   map[*yaml.Node]int64
}

func (b *ruleImportYAMLBudget) check(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode {
		size, ok := b.anchors[node.Alias]
		if !ok {
			return fmt.Errorf("alias %q refers to an anchor outside this document", node.Value)
		}
		if size == 0 {
			return fmt.Errorf("alias %q refers to an anchor that contains itself", node.Value)
		}
		return b.charge(size)
	}

	before := b.remaining
	if node.Anchor != "" {
		b.anchors[node] = 0 // Mark an anchor on the active path until its size is known.
	}
	// Delimiters and a separator for collections. For a mapping, each key
	// and value already carries one separator, covering colons and commas.
	size := int64(3)
	if node.Kind == yaml.ScalarNode {
		// Retag original nodes before mapping keys are copied. Aliases must
		// decode timestamps as text, matching the source node's charge.
		if node.ShortTag() == "!!timestamp" {
			node.Tag = "!!str"
		}
		quoted, err := json.Marshal(node.Value)
		if err != nil {
			return err
		}
		size = max(int64(len(quoted)), 5) // Include null and boolean spellings.
		switch node.ShortTag() {
		case "!!int", "!!float":
			size = max(size, 32) // JSON can serialize a number longer than its YAML token.
		case "!!binary":
			size = max(size, 6*int64(len(node.Value))+2) // Decoded bytes may need JSON escaping.
		}
		size++
	}
	if err := b.charge(size); err != nil {
		return err
	}
	for _, child := range node.Content {
		if err := b.check(child); err != nil {
			return err
		}
	}
	if node.Anchor != "" {
		b.anchors[node] = before - b.remaining
	}
	return nil
}

func (b *ruleImportYAMLBudget) charge(size int64) error {
	if size > b.remaining {
		return fmt.Errorf("expanded rule import input exceeds the %d-byte limit", b.limit)
	}
	b.remaining -= size
	return nil
}

// preserveRuleImportYAMLDurations uses the resolved nodes for duration text.
// Decode mappings one level at a time so merge precedence matches yaml.v3
// without interpreting label or annotation keys as rule fields.
func preserveRuleImportYAMLDurations(root *yaml.Node, value any) error {
	fields, ok := value.(map[string]any)
	if !ok {
		return nil // The shape check reports this invalid input.
	}
	nodes, err := ruleImportYAMLMapping(root)
	if err != nil {
		return err
	}
	if _, ok := fields["name"].(string); ok {
		return preserveRuleImportYAMLGroupDurations(nodes, fields)
	}
	for key, value := range fields {
		groups, ok := value.([]any)
		if !ok {
			continue
		}
		list := ruleImportYAMLTarget(nodes[key])
		for i, value := range groups {
			group, ok := value.(map[string]any)
			if !ok {
				continue
			}
			groupNodes, err := ruleImportYAMLMapping(list.Content[i])
			if err != nil {
				return err
			}
			if err := preserveRuleImportYAMLGroupDurations(groupNodes, group); err != nil {
				return err
			}
		}
	}
	return nil
}

func preserveRuleImportYAMLGroupDurations(nodes map[string]yaml.Node, group map[string]any) error {
	preserveRuleImportYAMLScalars(nodes, group, "interval", "query_offset")
	if rules, ok := group["rules"].([]any); ok {
		list := ruleImportYAMLTarget(nodes["rules"])
		for i, value := range rules {
			if rule, ok := value.(map[string]any); ok {
				ruleNodes, err := ruleImportYAMLMapping(list.Content[i])
				if err != nil {
					return err
				}
				preserveRuleImportYAMLScalars(ruleNodes, rule, "for", "keep_firing_for")
			}
		}
	}
	return nil
}

func preserveRuleImportYAMLScalars(nodes map[string]yaml.Node, values map[string]any, names ...string) {
	for _, name := range names {
		if node := ruleImportYAMLTarget(nodes[name]); node.Kind == yaml.ScalarNode && values[name] != nil {
			values[name] = node.Value
		}
	}
}

func ruleImportYAMLMapping(node *yaml.Node) (map[string]yaml.Node, error) {
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return nil, fmt.Errorf("resolve YAML mapping: %w", err)
	}
	return fields, nil
}

func ruleImportYAMLTarget(node yaml.Node) *yaml.Node {
	if node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return new(node)
}

func restoreRuleImportYAMLKeys(value any) {
	switch value := value.(type) {
	case map[string]any:
		var restored map[string]any
		for key, child := range value {
			restoreRuleImportYAMLKeys(child)
			if original, ok := strings.CutPrefix(key, ruleImportYAMLKeyPrefix); ok {
				if restored == nil {
					restored = make(map[string]any)
				}
				restored[original] = child
				delete(value, key)
			}
		}
		maps.Copy(value, restored)
	case []any:
		for _, child := range value {
			restoreRuleImportYAMLKeys(child)
		}
	}
}
