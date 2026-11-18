package alert

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// ruleImportInput accepts namespace maps in addition to the two ruler file shapes.
type ruleImportInput struct {
	Groups     []RulerRuleGroup
	Namespaces map[string][]RulerRuleGroup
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
		if !ruleGroupListShape(groups) {
			return errors.New("groups wrapper must contain a list of rule groups with name and rules")
		}
		return json.Unmarshal(groups, &in.Groups)
	}
	if ruleGroupShape(fields) {
		for key := range fields {
			switch key {
			case "name", "rules", "interval", "query_offset", "limit", "labels",
				"source_tenants", "evaluation_delay", "align_evaluation_time_on_interval":
			default:
				return fmt.Errorf("unexpected field %q in a bare rule group", key)
			}
		}
		var group RulerRuleGroup
		if err := json.Unmarshal(data, &group); err != nil {
			return err
		}
		in.Groups = []RulerRuleGroup{group}
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if !ruleGroupListShape(fields[key]) {
			return fmt.Errorf("ambiguous or mixed rule import input: %q must contain a list of rule groups with name and rules in a namespace map", key)
		}
	}
	if err := json.Unmarshal(data, &in.Namespaces); err != nil {
		return err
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

func ruleGroupListShape(data json.RawMessage) bool {
	var groups []map[string]json.RawMessage
	if err := json.Unmarshal(data, &groups); err != nil || groups == nil {
		return false
	}
	for _, group := range groups {
		if !ruleGroupShape(group) {
			return false
		}
	}
	return true
}

func ruleGroupShape(fields map[string]json.RawMessage) bool {
	var name *string
	if err := json.Unmarshal(fields["name"], &name); err != nil || name == nil {
		return false
	}
	var rules []map[string]json.RawMessage
	if err := json.Unmarshal(fields["rules"], &rules); err != nil || rules == nil {
		return false
	}
	for _, rule := range rules {
		if _, ok := rule["expr"]; !ok {
			return false
		}
	}
	return true
}
