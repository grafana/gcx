package eval

import (
	"time"
)

//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type EvaluatorDefinition struct {
	// User-provided fields (spec)
	EvaluatorID string         `json:"evaluator_id"`
	Version     string         `json:"version"`
	Kind        string         `json:"kind"` // llm_judge, json_schema, regex, heuristic
	Description string         `json:"description,omitempty"`
	Config      map[string]any `json:"config"`
	OutputKeys  []OutputKey    `json:"output_keys,omitempty"`

	// Server-generated fields (stripped on push)
	TenantID              string     `json:"tenant_id,omitempty"`
	IsPredefined          bool       `json:"is_predefined,omitempty"`
	SourceTemplateID      string     `json:"source_template_id,omitempty"`
	SourceTemplateVersion string     `json:"source_template_version,omitempty"`
	CreatedBy             string     `json:"created_by,omitempty"`
	UpdatedBy             string     `json:"updated_by,omitempty"`
	DeletedAt             *time.Time `json:"deleted_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at,omitzero"`
	UpdatedAt             time.Time  `json:"updated_at,omitzero"`
}

// GetResourceName implements adapter.ResourceNamer.
func (e EvaluatorDefinition) GetResourceName() string { return e.EvaluatorID }

// SetResourceName implements adapter.ResourceIdentity.
func (e *EvaluatorDefinition) SetResourceName(name string) { e.EvaluatorID = name }

// OutputKey describes one output key of an evaluator.
type OutputKey struct {
	Key           string   `json:"key"`
	Type          string   `json:"type"`
	Description   string   `json:"description,omitempty"`
	Unit          string   `json:"unit,omitempty"`
	PassThreshold *float64 `json:"pass_threshold,omitempty"`
	Enum          []string `json:"enum,omitempty"`
	Min           *float64 `json:"min,omitempty"`
	Max           *float64 `json:"max,omitempty"`
	PassMatch     []string `json:"pass_match,omitempty"`
	PassValue     *bool    `json:"pass_value,omitempty"`
}

//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type RuleDefinition struct {
	// User-provided fields (spec)
	RuleID        string         `json:"rule_id"`
	Enabled       *bool          `json:"enabled,omitempty"` // nil: omitted, so create gets the server default (true) and update keeps the stored value
	Selector      string         `json:"selector"`          // user_visible_turn, all_assistant_generations, conversation, etc.
	Match         map[string]any `json:"match,omitempty"`
	SampleRate    *float64       `json:"sample_rate,omitempty"` // nil: omitted, so create gets the server default and update keeps the stored value
	EvaluatorIDs  []string       `json:"evaluator_ids"`
	AlertRuleUIDs []string       `json:"alert_rule_uids,omitempty"`
	// MinIdleSeconds is required by the backend when Selector is "conversation":
	// it is the idle period after which a conversation is considered complete and
	// eligible for evaluation. A pointer so it is omitted for non-conversation rules.
	MinIdleSeconds *int `json:"min_idle_seconds,omitempty"`
	// Actions are managed through the nested rule-actions API. They are
	// included in gcx rule documents for inspection and reconciliation, but
	// stripped before the rule endpoint receives a create/update request.
	Actions *[]RuleAction `json:"actions,omitempty"`
	// ExecutionMode is "parallel" (the server default: every evaluator runs) or
	// "sequential" (EvaluatorIDs is an ordered gate chain, and each evaluator
	// must pass before the next one runs). Omitted when empty, so create keeps
	// the server default and update leaves the stored mode unchanged.
	ExecutionMode string `json:"execution_mode,omitempty"`
	// FilterableTagKeys are generation tag keys exposed as
	// agento11y_eval_tag_<key> labels on evaluation score metrics. They don't
	// change which generations the rule matches. omitzero rather than
	// omitempty: nil is omitted, so update keeps the stored keys, but an
	// explicit empty list is sent, which is how update clears them.
	FilterableTagKeys []string `json:"filterable_tag_keys,omitzero"`

	// Server-generated fields (stripped on push)
	TenantID  string     `json:"tenant_id,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	CreatedAt time.Time  `json:"created_at,omitzero"`
	UpdatedAt time.Time  `json:"updated_at,omitzero"`
}

// RuleAction is an action attached to an evaluator rule.
type RuleAction struct {
	ActionID     string              `json:"action_id,omitempty"`
	RuleID       string              `json:"rule_id,omitempty"`
	Condition    RuleActionCondition `json:"condition"`
	ActionConfig RuleActionConfig    `json:"action_config"`
	Enabled      *bool               `json:"enabled,omitempty"` // nil: omitted, so create gets the server default (true) and update keeps the stored value
	TenantID     string              `json:"tenant_id,omitempty"`
	CreatedBy    string              `json:"created_by,omitempty"`
	UpdatedBy    string              `json:"updated_by,omitempty"`
	CreatedAt    time.Time           `json:"created_at,omitzero"`
	UpdatedAt    time.Time           `json:"updated_at,omitzero"`
}

type RuleActionCondition struct {
	Kind  string                 `json:"kind"`
	Score *RuleActionScoreTarget `json:"score,omitempty"`
}

type RuleActionScoreTarget struct {
	EvaluatorID string   `json:"evaluator_id"`
	ScoreKey    string   `json:"score_key"`
	Operator    string   `json:"operator"`
	Number      *float64 `json:"number,omitempty"`
	String      *string  `json:"string,omitempty"`
	Bool        *bool    `json:"bool,omitempty"`
}

type RuleActionConfig struct {
	Kind          string   `json:"kind"`
	CollectionIDs []string `json:"collection_ids,omitempty"`
}

// GetResourceName implements adapter.ResourceNamer.
func (r RuleDefinition) GetResourceName() string { return r.RuleID }

// SetResourceName implements adapter.ResourceIdentity.
func (r *RuleDefinition) SetResourceName(name string) { r.RuleID = name }

//nolint:recvcheck // Mixed receivers are intentional for Go generics TypedCRUD compatibility.
type HookRuleDefinition struct {
	// User-provided fields (spec)
	RuleID       string            `json:"rule_id"`
	Enabled      bool              `json:"enabled"`
	Phase        string            `json:"phase"` // preflight | postflight
	Priority     int               `json:"priority"`
	Selector     string            `json:"selector"` // user_visible_turn | all_assistant_generations | tool_call_steps | errored_generations | all
	Match        map[string]any    `json:"match,omitempty"`
	EvaluatorIDs []string          `json:"evaluator_ids,omitempty"`
	ActionOnFail string            `json:"action_on_fail"` // deny | warn
	ShortCircuit bool              `json:"short_circuit"`
	ToolFilter   *ToolFilterConfig `json:"tool_filter,omitempty"`
	// Redact is the server's canonical field name (the response also uses "redact").
	// Sigil accepts a legacy "transform" alias on input but always emits "redact",
	// so using "redact" here keeps create/get round-trips symmetric.
	Redact *TransformConfig `json:"redact,omitempty"`

	// Server-generated fields (stripped on push)
	TenantID  string     `json:"tenant_id,omitempty"`
	CreatedBy string     `json:"created_by,omitempty"`
	UpdatedBy string     `json:"updated_by,omitempty"`
	DeletedAt *time.Time `json:"deleted_at,omitempty"`
	CreatedAt time.Time  `json:"created_at,omitzero"`
	UpdatedAt time.Time  `json:"updated_at,omitzero"`
}

// GetResourceName implements adapter.ResourceNamer.
func (r HookRuleDefinition) GetResourceName() string { return r.RuleID }

// SetResourceName implements adapter.ResourceIdentity.
func (r *HookRuleDefinition) SetResourceName(name string) { r.RuleID = name }

// ToolFilterConfig blocks named tool calls from reaching the model.
type ToolFilterConfig struct {
	BlockedNames []string `json:"blocked_names"`
}

// TransformConfig redacts generation content by matching regex patterns. On a
// match the server replaces the text with a placeholder derived from the
// pattern id; there is no caller-supplied replacement string.
type TransformConfig struct {
	Patterns []TransformPattern `json:"patterns"`
}

// TransformPattern is a single regex applied by a redact rule. The server's
// schema is exactly {id, regex} — it rejects any other field (e.g. a
// "replacement" key) with 400 unknown field.
type TransformPattern struct {
	ID    string `json:"id,omitempty"`
	Regex string `json:"regex"`
}

// TemplateDefinition is a list item from GET /eval/templates.
type TemplateDefinition struct {
	TemplateID    string     `json:"template_id"`
	Scope         string     `json:"scope"` // global, tenant
	Kind          string     `json:"kind"`
	LatestVersion string     `json:"latest_version,omitempty"`
	Description   string     `json:"description,omitempty"`
	TenantID      string     `json:"tenant_id,omitempty"`
	CreatedBy     string     `json:"created_by,omitempty"`
	UpdatedBy     string     `json:"updated_by,omitempty"`
	DeletedAt     *time.Time `json:"deleted_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at,omitzero"`
	UpdatedAt     time.Time  `json:"updated_at,omitzero"`
}

// TemplateDetail is the full response from GET /eval/templates/{id}.
// Uses map[string]any because it includes nested config, output_keys, and versions.
type TemplateDetail map[string]any

// TemplateVersion is a version item from GET /eval/templates/{id}/versions.
type TemplateVersion struct {
	TemplateID string         `json:"template_id"`
	Version    string         `json:"version"`
	Config     map[string]any `json:"config,omitempty"`
	OutputKeys []OutputKey    `json:"output_keys,omitempty"`
	Changelog  string         `json:"changelog,omitempty"`
	CreatedBy  string         `json:"created_by,omitempty"`
	UpdatedBy  string         `json:"updated_by,omitempty"`
	CreatedAt  time.Time      `json:"created_at,omitzero"`
	UpdatedAt  time.Time      `json:"updated_at,omitzero"`
}

// EvalTestRequest is the request body for POST /eval:test.
type EvalTestRequest struct {
	Kind           string         `json:"kind"`
	Config         map[string]any `json:"config"`
	OutputKeys     []OutputKey    `json:"output_keys"`
	GenerationID   string         `json:"generation_id,omitempty"`
	GenerationData any            `json:"generation_data,omitempty"`
	ConversationID string         `json:"conversation_id,omitempty"`
	From           *time.Time     `json:"from,omitempty"`
	To             *time.Time     `json:"to,omitempty"`
	At             *time.Time     `json:"at,omitempty"`
}

// EvalTestResponse is the response from POST /eval:test.
type EvalTestResponse struct {
	GenerationID    string          `json:"generation_id"`
	ConversationID  string          `json:"conversation_id"`
	Scores          []EvalTestScore `json:"scores"`
	ExecutionTimeMs int64           `json:"execution_time_ms"`
}

// EvalTestScore is a single score returned by eval:test.
type EvalTestScore struct {
	Key         string         `json:"key"`
	Type        string         `json:"type"`
	Value       any            `json:"value"`
	Passed      *bool          `json:"passed,omitempty"`
	Explanation string         `json:"explanation,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// JudgeProvider is a provider from GET /eval/judge/providers.
type JudgeProvider struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// JudgeModel is a model from GET /eval/judge/models.
type JudgeModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Provider      string `json:"provider"`
	ContextWindow int    `json:"context_window"`
}
