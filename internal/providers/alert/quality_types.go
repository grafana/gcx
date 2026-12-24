package alert

import cmdio "github.com/grafana/gcx/internal/output"

// QualityList is the response of the Alert Advisor non-compliant rules
// endpoint. It mirrors alertrulequality.alerting.grafana.app/v0alpha1
// NonCompliantRuleList.
type QualityList struct {
	// Rules is one page of non-compliant rules.
	Rules []QualityRule `json:"rules"`
	// NonCompliant is the number of non-compliant rules before filters.
	NonCompliant int64 `json:"nonCompliant"`
	// Total is the number of rules checked before filters.
	Total int64 `json:"total"`
	// Matched is the number of non-compliant rules that pass the filters, across all pages.
	Matched int64 `json:"matched"`
	// ComplianceScore is the share of compliant rules on a 0 to 10 scale. It is
	// absent when the policy requires nothing.
	ComplianceScore *float64 `json:"complianceScore,omitempty"`
	// ListMeta discloses a partial page. It is set by the command, never by the endpoint.
	ListMeta *cmdio.ListMeta `json:"list_meta,omitempty" yaml:"list_meta,omitempty"`
}

// ListItemsKey names the item list for --json field selection.
func (*QualityList) ListItemsKey() string { return "rules" }

// QualityRule is an alert rule that misses at least one required field.
type QualityRule struct {
	RuleUID     string `json:"ruleUID"`
	FolderUID   string `json:"folderUID"`
	FolderTitle string `json:"folderTitle"`
	Group       string `json:"group"`
	Title       string `json:"title"`
	// ManagerKind says who manages the rule (e.g. "terraform"). It is empty
	// when the rule is managed in the UI.
	ManagerKind string           `json:"managerKind,omitempty"`
	Findings    []QualityFinding `json:"findings"`
}

// QualityFinding is one required field a rule misses.
type QualityFinding struct {
	// Kind is "annotation" or "label".
	Kind string `json:"kind"`
	Key  string `json:"key"`
	// Enforced findings block rule writes, the others are detect-only.
	Enforced bool `json:"enforced"`
}
