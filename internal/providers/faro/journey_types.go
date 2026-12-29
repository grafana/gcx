package faro

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/goccy/go-yaml"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/gcxerrors"
)

const (
	journeyKind                  = "FaroJourney"
	journeyMinSteps              = 2
	journeyMaxSteps              = 10
	journeyDefaultWindowSeconds  = 1800
	journeyMaxNameLength         = 255
	journeyMaxDescriptionLength  = 1024
	journeyMaxStepValueLength    = 1024
	journeyMaxRetentionDays      = 30
	journeyListResultType        = "gcx.faro.journey_list"
	journeyQueryResultType       = "gcx.faro.journey_query"
	journeyResultSchemaVersion   = "1"
	journeyDefaultListLimit      = 50
	journeyMaxTrendBuckets       = 120
	journeyRetentionClockSkewPad = time.Minute
)

// JourneyStepType identifies how a journey step matches a Faro event.
type JourneyStepType string

const (
	JourneyStepNavigation           JourneyStepType = "navigation"
	JourneyStepNavigationTransition JourneyStepType = "navigation_transition"
	JourneyStepUserAction           JourneyStepType = "user_action"
	JourneyStepCustomEvent          JourneyStepType = "custom_event"
	JourneyStepHTTPRequest          JourneyStepType = "http_request"
)

// Valid reports whether t is a supported journey step type.
func (t JourneyStepType) Valid() bool {
	switch t {
	case JourneyStepNavigation,
		JourneyStepNavigationTransition,
		JourneyStepUserAction,
		JourneyStepCustomEvent,
		JourneyStepHTTPRequest:
		return true
	default:
		return false
	}
}

// JourneyHTTPResultFilter selects which HTTP responses an http_request step matches.
type JourneyHTTPResultFilter string

const (
	JourneyHTTPResultAll     JourneyHTTPResultFilter = "all"
	JourneyHTTPResultSuccess JourneyHTTPResultFilter = "success"
)

// Valid reports whether f is a supported HTTP result filter.
func (f JourneyHTTPResultFilter) Valid() bool {
	return f == JourneyHTTPResultAll || f == JourneyHTTPResultSuccess
}

// JourneyStep is one ordered step in a gcx critical user journey definition.
// File order determines position and goal; wire position/isGoal are derived.
type JourneyStep struct {
	Type         JourneyStepType         `json:"type" yaml:"type"`
	Value        string                  `json:"value,omitempty" yaml:"value,omitempty"`
	FromPageID   string                  `json:"fromPageId,omitempty" yaml:"fromPageId,omitempty"`
	ToPageID     string                  `json:"toPageId,omitempty" yaml:"toPageId,omitempty"`
	Method       string                  `json:"method,omitempty" yaml:"method,omitempty"`
	ResultFilter JourneyHTTPResultFilter `json:"resultFilter,omitempty" yaml:"resultFilter,omitempty"`
}

// DisplayLabel renders a short human-readable summary of the step for tables and previews.
func (s JourneyStep) DisplayLabel() string {
	switch s.Type {
	case JourneyStepNavigationTransition:
		return s.FromPageID + " -> " + s.ToPageID
	case JourneyStepHTTPRequest:
		label := s.Value
		if s.Method != "" {
			label = s.Method + " " + label
		}
		if s.ResultFilter == JourneyHTTPResultSuccess {
			label += " (2xx)"
		}
		return label
	default:
		return s.Value
	}
}

// JourneyDefinition is the gcx definition and export format for a critical user journey.
// A full export from get-journey includes id, appId and updatedAt and is accepted directly
// as update-journey or query-journey -f input.
type JourneyDefinition struct {
	ID                   string        `json:"id,omitempty" yaml:"id,omitempty"`
	AppID                string        `json:"appId,omitempty" yaml:"appId,omitempty"`
	Name                 string        `json:"name" yaml:"name"`
	Description          *string       `json:"description,omitempty" yaml:"description,omitempty"`
	DefaultWindowSeconds *int          `json:"defaultWindowSeconds,omitempty" yaml:"defaultWindowSeconds,omitempty"`
	Steps                []JourneyStep `json:"steps" yaml:"steps"`
	CreatedAt            *time.Time    `json:"createdAt,omitempty" yaml:"createdAt,omitempty"`
	UpdatedAt            *time.Time    `json:"updatedAt,omitempty" yaml:"updatedAt,omitempty"`
}

// effectiveWindowSeconds returns the configured positive completion window or the default.
func (d JourneyDefinition) effectiveWindowSeconds() int {
	if d.DefaultWindowSeconds != nil && *d.DefaultWindowSeconds > 0 {
		return *d.DefaultWindowSeconds
	}
	return journeyDefaultWindowSeconds
}

// cloneEditable returns a copy with read-only export metadata stripped so previews and
// writes hold only the effective definition fields.
func (d JourneyDefinition) cloneEditable() JourneyDefinition {
	out := JourneyDefinition{
		Name:  d.Name,
		Steps: slices.Clone(d.Steps),
	}
	if d.Description != nil && *d.Description != "" {
		desc := *d.Description
		out.Description = &desc
	}
	if d.DefaultWindowSeconds != nil {
		win := *d.DefaultWindowSeconds
		out.DefaultWindowSeconds = &win
	}
	return out
}

// journeyStepAPI is the wire representation exchanged with the Faro journeys API.
type journeyStepAPI struct {
	Position     int                     `json:"position"`
	Type         JourneyStepType         `json:"type"`
	Value        string                  `json:"value,omitempty"`
	FromPageID   string                  `json:"fromPageId,omitempty"`
	ToPageID     string                  `json:"toPageId,omitempty"`
	Method       string                  `json:"method,omitempty"`
	ResultFilter JourneyHTTPResultFilter `json:"resultFilter,omitempty"`
	IsGoal       bool                    `json:"isGoal"`
}

// journeyAPI is the wire representation exchanged with the Faro journeys API.
type journeyAPI struct {
	ID                   int64            `json:"id,omitempty"`
	Name                 string           `json:"name"`
	Description          *string          `json:"description,omitempty"`
	DefaultWindowSeconds int              `json:"defaultWindowSeconds"`
	Steps                []journeyStepAPI `json:"steps"`
	CreatedAt            *time.Time       `json:"createdAt,omitempty"`
	UpdatedAt            *time.Time       `json:"updatedAt,omitempty"`
}

type navigationTransitionWireValue struct {
	FromPageID string `json:"fromPageId"`
	ToPageID   string `json:"toPageId"`
}

type httpRequestWireValue struct {
	URL          string                  `json:"url"`
	Method       string                  `json:"method,omitempty"`
	ResultFilter JourneyHTTPResultFilter `json:"resultFilter"`
}

func usageErrorf(formatStr string, args ...any) error {
	exitCode := gcxerrors.ExitUsageError
	return &gcxerrors.DetailedError{
		Summary:  fmt.Sprintf(formatStr, args...),
		ExitCode: &exitCode,
	}
}

// parsePositiveDecimalID validates that raw is a canonical positive base-10 integer string.
func parsePositiveDecimalID(raw, label string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", usageErrorf("%s is required", label)
	}
	for i := range len(raw) {
		if raw[i] < '0' || raw[i] > '9' {
			return "", usageErrorf("%s must be a positive decimal ID, got %q", label, raw)
		}
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 {
		return "", usageErrorf("%s must be a positive decimal ID, got %q", label, raw)
	}
	return strconv.FormatInt(n, 10), nil
}

// validateJourneyDefinition validates all user-editable fields of def.
// Callers must resolve DefaultWindowSeconds before calling this function.
func validateJourneyDefinition(def JourneyDefinition) error {
	if strings.TrimSpace(def.Name) == "" {
		return usageErrorf("journey name is required")
	}
	if utf8.RuneCountInString(def.Name) > journeyMaxNameLength {
		return usageErrorf("journey name must be at most %d characters", journeyMaxNameLength)
	}
	if def.Description != nil && utf8.RuneCountInString(*def.Description) > journeyMaxDescriptionLength {
		return usageErrorf("journey description must be at most %d characters", journeyMaxDescriptionLength)
	}
	if def.DefaultWindowSeconds == nil || *def.DefaultWindowSeconds <= 0 {
		return usageErrorf("defaultWindowSeconds must be a positive integer")
	}

	n := len(def.Steps)
	if n < journeyMinSteps || n > journeyMaxSteps {
		return usageErrorf("a journey must have between %d and %d steps, got %d", journeyMinSteps, journeyMaxSteps, n)
	}

	for i, step := range def.Steps {
		if err := validateJourneyStep(step, i+1); err != nil {
			return err
		}
	}
	return nil
}

func validateJourneyStep(step JourneyStep, pos int) error {
	if !step.Type.Valid() {
		return usageErrorf("step %d has unsupported type %q; use navigation, navigation_transition, user_action, custom_event, or http_request", pos, step.Type)
	}
	if step.Type != JourneyStepHTTPRequest && (step.Method != "" || step.ResultFilter != "") {
		return usageErrorf("step %d: only http_request steps may set method or resultFilter", pos)
	}

	var encodedMatchValue string
	switch step.Type {
	case JourneyStepNavigationTransition:
		if strings.TrimSpace(step.Value) != "" {
			return usageErrorf("step %d: navigation_transition must set fromPageId and toPageId, not value", pos)
		}
		if strings.TrimSpace(step.FromPageID) == "" || strings.TrimSpace(step.ToPageID) == "" {
			return usageErrorf("step %d: navigation_transition requires non-empty fromPageId and toPageId", pos)
		}
		b, err := json.Marshal(navigationTransitionWireValue{
			FromPageID: step.FromPageID,
			ToPageID:   step.ToPageID,
		})
		if err != nil {
			return usageErrorf("step %d: invalid navigation_transition criteria: %v", pos, err)
		}
		encodedMatchValue = string(b)

	case JourneyStepHTTPRequest:
		if strings.TrimSpace(step.FromPageID) != "" || strings.TrimSpace(step.ToPageID) != "" {
			return usageErrorf("step %d: only navigation_transition steps may set fromPageId or toPageId", pos)
		}
		if strings.TrimSpace(step.Value) == "" {
			return usageErrorf("step %d: http_request requires a value", pos)
		}
		if !validJourneyHTTPURL(step.Value) {
			return usageErrorf("step %d: http_request value must be a route starting with '/' (not '//') or an absolute http(s) URL template with no query string or fragment", pos)
		}
		if step.Method != "" && !validJourneyHTTPMethod(step.Method) {
			return usageErrorf("step %d: http_request method %q must be an uppercase HTTP method token", pos, step.Method)
		}
		rf := step.ResultFilter
		if rf != "" && !rf.Valid() {
			return usageErrorf("step %d: http_request resultFilter %q must be \"all\" or \"success\"", pos, rf)
		}
		if rf == "" {
			rf = JourneyHTTPResultAll
		}
		b, err := json.Marshal(httpRequestWireValue{
			URL:          step.Value,
			Method:       step.Method,
			ResultFilter: rf,
		})
		if err != nil {
			return usageErrorf("step %d: invalid http_request criteria: %v", pos, err)
		}
		encodedMatchValue = string(b)

	default:
		if strings.TrimSpace(step.FromPageID) != "" || strings.TrimSpace(step.ToPageID) != "" {
			return usageErrorf("step %d: only navigation_transition steps may set fromPageId or toPageId", pos)
		}
		if strings.TrimSpace(step.Value) == "" {
			return usageErrorf("step %d (%s): value is required", pos, step.Type)
		}
		encodedMatchValue = step.Value
	}

	if utf8.RuneCountInString(encodedMatchValue) > journeyMaxStepValueLength {
		return usageErrorf("step %d: match criteria exceeds maximum length of %d characters", pos, journeyMaxStepValueLength)
	}
	return nil
}

func validJourneyHTTPURL(value string) bool {
	if value == "" || strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return false
	}
	if strings.ContainsAny(value, "?#") {
		return false
	}
	if strings.HasPrefix(value, "/") {
		return !strings.HasPrefix(value, "//")
	}
	parsed, err := url.Parse(value)
	return err == nil && parsed.IsAbs() && parsed.Hostname() != "" &&
		(strings.EqualFold(parsed.Scheme, "http") || strings.EqualFold(parsed.Scheme, "https"))
}

func validJourneyHTTPMethod(method string) bool {
	if method == "" || method != strings.ToUpper(method) {
		return false
	}
	for i := range len(method) {
		c := method[i]
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

// journeySummaryFromAPI converts a server response for list views without
// enforcing per-step criteria validation, so one journey with a future or
// unrecognized step type cannot prevent listing all other journeys for an app.
func journeySummaryFromAPI(appID string, api journeyAPI) (JourneyDefinition, error) {
	if api.ID <= 0 {
		return JourneyDefinition{}, fmt.Errorf("faro: invalid journey response: missing positive id (got %d)", api.ID)
	}
	win := api.DefaultWindowSeconds
	if win <= 0 {
		win = journeyDefaultWindowSeconds
	}
	var desc *string
	if api.Description != nil && *api.Description != "" {
		d := *api.Description
		desc = &d
	}
	steps := make([]JourneyStep, len(api.Steps))
	for i, s := range api.Steps {
		steps[i] = JourneyStep{
			Type:         s.Type,
			Value:        s.Value,
			FromPageID:   s.FromPageID,
			ToPageID:     s.ToPageID,
			Method:       s.Method,
			ResultFilter: s.ResultFilter,
		}
	}
	return JourneyDefinition{
		ID:                   strconv.FormatInt(api.ID, 10),
		AppID:                appID,
		Name:                 api.Name,
		Description:          desc,
		DefaultWindowSeconds: &win,
		Steps:                steps,
		CreatedAt:            api.CreatedAt,
		UpdatedAt:            api.UpdatedAt,
	}, nil
}

// journeyFromAPI canonicalizes a server response by sorting steps by position
// and rejecting malformed positions, inconsistent goal markers, or unsupported criteria.
func journeyFromAPI(appID string, api journeyAPI) (JourneyDefinition, error) {
	if api.ID <= 0 {
		return JourneyDefinition{}, fmt.Errorf("faro: invalid journey response: missing positive id (got %d)", api.ID)
	}
	n := len(api.Steps)
	if n < journeyMinSteps || n > journeyMaxSteps {
		return JourneyDefinition{}, fmt.Errorf("faro: journey %d has %d steps (expected %d..%d)", api.ID, n, journeyMinSteps, journeyMaxSteps)
	}

	sortedSteps := slices.Clone(api.Steps)
	slices.SortStableFunc(sortedSteps, func(a, b journeyStepAPI) int {
		return a.Position - b.Position
	})

	seen := make(map[int]bool, n)
	goals := 0
	goalPos := 0
	steps := make([]JourneyStep, n)

	for i, s := range sortedSteps {
		if s.Position < 1 || s.Position > n {
			return JourneyDefinition{}, fmt.Errorf("faro: journey %d has step position %d out of range 1..%d", api.ID, s.Position, n)
		}
		if seen[s.Position] {
			return JourneyDefinition{}, fmt.Errorf("faro: journey %d has duplicate step position %d", api.ID, s.Position)
		}
		seen[s.Position] = true
		if s.IsGoal {
			goals++
			goalPos = s.Position
		}

		step := JourneyStep{
			Type:         s.Type,
			Value:        s.Value,
			FromPageID:   s.FromPageID,
			ToPageID:     s.ToPageID,
			Method:       s.Method,
			ResultFilter: s.ResultFilter,
		}
		if step.Type == JourneyStepHTTPRequest && step.ResultFilter == "" {
			step.ResultFilter = JourneyHTTPResultAll
		}
		if err := validateJourneyStep(step, s.Position); err != nil {
			return JourneyDefinition{}, fmt.Errorf("faro: journey %d has malformed or unsupported step %d: %w", api.ID, s.Position, err)
		}
		steps[i] = step
	}

	for p := 1; p <= n; p++ {
		if !seen[p] {
			return JourneyDefinition{}, fmt.Errorf("faro: journey %d has non-contiguous step positions (missing %d)", api.ID, p)
		}
	}
	if goals != 1 || goalPos != n {
		return JourneyDefinition{}, fmt.Errorf("faro: journey %d must have exactly one goal marker on the last step (found %d goals, last at %d)", api.ID, goals, goalPos)
	}

	win := api.DefaultWindowSeconds
	if win <= 0 {
		win = journeyDefaultWindowSeconds
	}

	var desc *string
	if api.Description != nil && *api.Description != "" {
		d := *api.Description
		desc = &d
	}

	return JourneyDefinition{
		ID:                   strconv.FormatInt(api.ID, 10),
		AppID:                appID,
		Name:                 api.Name,
		Description:          desc,
		DefaultWindowSeconds: &win,
		Steps:                steps,
		CreatedAt:            api.CreatedAt,
		UpdatedAt:            api.UpdatedAt,
	}, nil
}

// journeyToAPI validates def and derives wire positions (1..N) and isGoal (last step only).
// Read-only metadata (id, appId, timestamps) is stripped.
func journeyToAPI(def JourneyDefinition) (journeyAPI, error) {
	if err := validateJourneyDefinition(def); err != nil {
		return journeyAPI{}, err
	}

	wireSteps := make([]journeyStepAPI, len(def.Steps))
	for i, s := range def.Steps {
		rf := s.ResultFilter
		if s.Type == JourneyStepHTTPRequest && rf == "" {
			rf = JourneyHTTPResultAll
		}
		wireSteps[i] = journeyStepAPI{
			Position:     i + 1,
			Type:         s.Type,
			Value:        s.Value,
			FromPageID:   s.FromPageID,
			ToPageID:     s.ToPageID,
			Method:       s.Method,
			ResultFilter: rf,
			IsGoal:       i == len(def.Steps)-1,
		}
	}

	var desc *string
	if def.Description != nil && *def.Description != "" {
		d := *def.Description
		desc = &d
	}

	return journeyAPI{
		Name:                 def.Name,
		Description:          desc,
		DefaultWindowSeconds: *def.DefaultWindowSeconds,
		Steps:                wireSteps,
	}, nil
}

// readJourneyFromFile parses one YAML or JSON object from file (or stdin when "-")
// into a JourneyDefinition, rejecting unknown fields and non-object documents.
func readJourneyFromFile(file string, stdin io.Reader) (*JourneyDefinition, error) {
	var reader io.Reader
	if file == "-" {
		reader = stdin
	} else {
		f, err := os.Open(file)
		if err != nil {
			return nil, fmt.Errorf("failed to open journey file %s: %w", file, err)
		}
		defer f.Close()
		reader = f
	}

	rawBytes, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read journey input: %w", err)
	}
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		return nil, usageErrorf("journey definition file is empty")
	}

	yamlCodec := format.NewYAMLCodec()
	var raw any
	if err := yamlCodec.Decode(bytes.NewReader(rawBytes), &raw); err != nil {
		exitCode := gcxerrors.ExitUsageError
		return nil, &gcxerrors.DetailedError{
			Summary:  "Invalid journey definition file",
			Details:  "The file must be a single valid YAML or JSON object.",
			Parent:   err,
			ExitCode: &exitCode,
		}
	}

	// format.NewYAMLCodec decodes only the first document; inspect the raw stream
	// directly so multi-document YAML or concatenated objects are rejected.
	streamDec := yaml.NewDecoder(bytes.NewReader(rawBytes))
	var firstDoc any
	if err := streamDec.Decode(&firstDoc); err != nil {
		exitCode := gcxerrors.ExitUsageError
		return nil, &gcxerrors.DetailedError{
			Summary:  "Invalid journey definition file",
			Details:  "The file must be a single valid YAML or JSON object.",
			Parent:   err,
			ExitCode: &exitCode,
		}
	}
	var secondDoc any
	if err := streamDec.Decode(&secondDoc); !errors.Is(err, io.EOF) {
		return nil, usageErrorf("journey definition must contain exactly one object")
	}

	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, usageErrorf("journey definition must be a single YAML or JSON object")
	}

	encoded, err := json.Marshal(obj)
	if err != nil {
		return nil, fmt.Errorf("failed to normalize journey definition: %w", err)
	}

	var def JourneyDefinition
	dec := json.NewDecoder(bytes.NewReader(encoded))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&def); err != nil {
		exitCode := gcxerrors.ExitUsageError
		return nil, &gcxerrors.DetailedError{
			Summary: "Invalid journey definition",
			Details: "The journey object could not be parsed. Unknown fields (including wire-only position/isGoal) are rejected.",
			Parent:  err,
			Suggestions: []string{
				"Export an existing journey to see the supported fields: gcx frontend journeys get <journey-id> --app <app> -o yaml",
				"Steps are ordered by array position; omit position and isGoal",
			},
			ExitCode: &exitCode,
		}
	}

	if def.ID != "" {
		normalizedID, err := parsePositiveDecimalID(def.ID, "id")
		if err != nil {
			return nil, err
		}
		def.ID = normalizedID
	}
	if def.AppID != "" {
		normalizedAppID, err := parsePositiveDecimalID(def.AppID, "appId")
		if err != nil {
			return nil, err
		}
		def.AppID = normalizedAppID
	}

	return &def, nil
}

// validateJourneyUpdateFileInput runs static checks on a replacement file before
// any network calls (name, description length, positive window if set, and 2..10 valid steps).
func validateJourneyUpdateFileInput(def JourneyDefinition) error {
	name := strings.TrimSpace(def.Name)
	if name == "" {
		return usageErrorf("journey name is required")
	}
	if utf8.RuneCountInString(name) > journeyMaxNameLength {
		return usageErrorf("journey name exceeds %d characters", journeyMaxNameLength)
	}
	if def.Description != nil && utf8.RuneCountInString(*def.Description) > journeyMaxDescriptionLength {
		return usageErrorf("journey description exceeds %d characters", journeyMaxDescriptionLength)
	}
	if def.DefaultWindowSeconds != nil && *def.DefaultWindowSeconds <= 0 {
		return usageErrorf("defaultWindowSeconds must be a positive integer, got %d", *def.DefaultWindowSeconds)
	}
	if len(def.Steps) < journeyMinSteps || len(def.Steps) > journeyMaxSteps {
		return usageErrorf("journey must have between %d and %d steps, got %d", journeyMinSteps, journeyMaxSteps, len(def.Steps))
	}
	for i, step := range def.Steps {
		if err := validateJourneyStep(step, i+1); err != nil {
			return err
		}
	}
	return nil
}

// parseJourneyWindowFlag parses --window as either positive integer seconds
// (e.g. "1800") or a Go duration string with whole seconds (e.g. "30m", "1h").
func parseJourneyWindowFlag(raw string) (int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, usageErrorf("--window cannot be empty; use a duration like 30m, 1h, or seconds like 1800")
	}
	allDigits := true
	for i := range len(trimmed) {
		if trimmed[i] < '0' || trimmed[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		secs, err := strconv.Atoi(trimmed)
		if err != nil || secs <= 0 {
			return 0, usageErrorf("--window must be a positive duration or integer seconds, got %q", raw)
		}
		return secs, nil
	}

	d, err := time.ParseDuration(trimmed)
	if err != nil {
		return 0, usageErrorf("invalid --window %q; use a duration like 5m, 30m, 1h, or positive seconds like 1800", raw)
	}
	if d <= 0 || d%time.Second != 0 {
		return 0, usageErrorf("--window must be a positive whole number of seconds, got %q", raw)
	}
	return int(d / time.Second), nil
}

// splitEscapedStepParts splits a --step string on unescaped commas while
// allowing \, and \\ escapes so step values containing commas remain expressible.
func splitEscapedStepParts(raw string) ([]string, error) {
	var parts []string
	var cur strings.Builder
	escaped := false
	for i := range len(raw) {
		ch := raw[i]
		if escaped {
			if ch != ',' && ch != '\\' {
				cur.WriteByte('\\')
			}
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' {
			escaped = true
			continue
		}
		if ch == ',' {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	if escaped {
		return nil, errors.New("trailing backslash escape")
	}
	parts = append(parts, cur.String())
	return parts, nil
}

// parseJourneyStepFlag parses one repeatable --step flag formatted as
// comma-separated key=value pairs (e.g. "type=http_request,value=/api/pay,method=POST,result=success").
func parseJourneyStepFlag(index int, raw string) (JourneyStep, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return JourneyStep{}, usageErrorf("step %d: --step value cannot be empty", index)
	}
	parts, err := splitEscapedStepParts(trimmed)
	if err != nil {
		return JourneyStep{}, usageErrorf("step %d: invalid --step %q: %v", index, raw, err)
	}

	var step JourneyStep
	seen := make(map[string]bool, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return JourneyStep{}, usageErrorf("step %d: empty key=value entry in --step %q", index, raw)
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			return JourneyStep{}, usageErrorf("step %d: expected key=value pair in --step, got %q", index, part)
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		canonicalKey, err := normalizeStepFlagKey(key)
		if err != nil {
			return JourneyStep{}, usageErrorf("step %d: %v", index, err)
		}
		if seen[canonicalKey] {
			return JourneyStep{}, usageErrorf("step %d: duplicate key %q in --step", index, canonicalKey)
		}
		seen[canonicalKey] = true

		switch canonicalKey {
		case "type":
			step.Type = JourneyStepType(val)
		case "value":
			step.Value = val
		case "fromPageId":
			step.FromPageID = val
		case "toPageId":
			step.ToPageID = val
		case "method":
			step.Method = val
		case "resultFilter":
			step.ResultFilter = JourneyHTTPResultFilter(val)
		}
	}

	if step.Type == "" {
		return JourneyStep{}, usageErrorf("step %d: type=<step-type> is required in --step", index)
	}
	if err := validateJourneyStep(step, index); err != nil {
		return JourneyStep{}, err
	}
	return step, nil
}

func normalizeStepFlagKey(key string) (string, error) {
	switch key {
	case "type":
		return "type", nil
	case "value":
		return "value", nil
	case "from", "fromPageId":
		return "fromPageId", nil
	case "to", "toPageId":
		return "toPageId", nil
	case "method":
		return "method", nil
	case "result", "resultFilter":
		return "resultFilter", nil
	default:
		return "", fmt.Errorf("unknown --step key %q (supported: type, value, from/fromPageId, to/toPageId, method, result/resultFilter)", key)
	}
}

func parseJourneyStepFlags(rawSteps []string) ([]JourneyStep, error) {
	if len(rawSteps) < journeyMinSteps || len(rawSteps) > journeyMaxSteps {
		return nil, usageErrorf("journey must have between %d and %d --step flags, got %d", journeyMinSteps, journeyMaxSteps, len(rawSteps))
	}
	steps := make([]JourneyStep, len(rawSteps))
	for i, raw := range rawSteps {
		step, err := parseJourneyStepFlag(i+1, raw)
		if err != nil {
			return nil, err
		}
		steps[i] = step
	}
	return steps, nil
}
