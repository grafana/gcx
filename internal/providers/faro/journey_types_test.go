package faro //nolint:testpackage // Exercises unexported validation and wire conversion helpers.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadJourneyFromFile_ValidAllFiveStepTypes(t *testing.T) {
	input := `
name: Full checkout
description: Covers every supported step type
defaultWindowSeconds: 1800
steps:
  - type: navigation
    value: /cart
  - type: navigation_transition
    fromPageId: /cart
    toPageId: /checkout
  - type: user_action
    value: Submit order
  - type: http_request
    value: /api/orders
    method: POST
    resultFilter: success
  - type: custom_event
    value: order_confirmed
`
	def, err := readJourneyFromFile("-", strings.NewReader(input))
	require.NoError(t, err)
	assert.Equal(t, "Full checkout", def.Name)
	require.NotNil(t, def.Description)
	assert.Equal(t, "Covers every supported step type", *def.Description)
	require.NotNil(t, def.DefaultWindowSeconds)
	assert.Equal(t, 1800, *def.DefaultWindowSeconds)
	require.Len(t, def.Steps, 5)
	require.NoError(t, validateJourneyDefinition(*def))

	wire, err := journeyToAPI(*def)
	require.NoError(t, err)
	require.Len(t, wire.Steps, 5)
	for i, s := range wire.Steps {
		assert.Equal(t, i+1, s.Position)
		assert.Equal(t, i == 4, s.IsGoal)
	}
	assert.Equal(t, JourneyHTTPResultSuccess, wire.Steps[3].ResultFilter)
}

func TestReadJourneyFromFile_RejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr string
	}{
		{
			name:    "empty file",
			input:   "   \n",
			wantErr: "empty",
		},
		{
			name:    "array instead of object",
			input:   "- name: a\n",
			wantErr: "single YAML or JSON object",
		},
		{
			name: "unknown top-level field",
			input: `name: Checkout
unknownField: 123
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`,
			wantErr: "Invalid journey definition",
		},
		{
			name: "wire-only position field rejected",
			input: `name: Checkout
steps:
  - {position: 1, type: navigation, value: /a}
  - {position: 2, type: navigation, value: /b}
`,
			wantErr: "Invalid journey definition",
		},
		{
			name: "wire-only isGoal field rejected",
			input: `name: Checkout
steps:
  - {type: navigation, value: /a, isGoal: false}
  - {type: navigation, value: /b, isGoal: true}
`,
			wantErr: "Invalid journey definition",
		},
		{
			name: "non-numeric id rejected",
			input: `id: abc
name: Checkout
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`,
			wantErr: "positive decimal ID",
		},
		{
			name: "non-numeric appId string rejected",
			input: `appId: "-5"
name: Checkout
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`,
			wantErr: "positive decimal ID",
		},
		{
			name: "numeric appId rejected as non-string",
			input: `appId: -5
name: Checkout
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
`,
			wantErr: "Invalid journey definition",
		},
		{
			name: "multi-document YAML rejected",
			input: `---
name: First
steps:
  - {type: navigation, value: /a}
  - {type: navigation, value: /b}
---
name: Second
steps:
  - {type: navigation, value: /c}
  - {type: navigation, value: /d}
`,
			wantErr: "exactly one object",
		},
		{
			name:    "concatenated JSON objects rejected",
			input:   `{"name":"First","steps":[{"type":"navigation","value":"/a"},{"type":"navigation","value":"/b"}]}{"name":"Second","steps":[{"type":"navigation","value":"/c"},{"type":"navigation","value":"/d"}]}`,
			wantErr: "Invalid journey definition file",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readJourneyFromFile("-", strings.NewReader(tc.input))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
			var detailed *gcxerrors.DetailedError
			if assert.ErrorAs(t, err, &detailed) && detailed.ExitCode != nil {
				assert.Equal(t, gcxerrors.ExitUsageError, *detailed.ExitCode)
			}
		})
	}
}

func TestValidateJourneyDefinition_Rules(t *testing.T) {
	validSteps := []JourneyStep{
		{Type: JourneyStepNavigation, Value: "/start"},
		{Type: JourneyStepCustomEvent, Value: "done"},
	}

	tests := []struct {
		name    string
		def     JourneyDefinition
		wantErr string
	}{
		{
			name: "blank name",
			def: JourneyDefinition{
				Name:                 "   ",
				DefaultWindowSeconds: new(1800),
				Steps:                validSteps,
			},
			wantErr: "journey name is required",
		},
		{
			name: "name over 255 runes",
			def: JourneyDefinition{
				Name:                 strings.Repeat("a", 256),
				DefaultWindowSeconds: new(1800),
				Steps:                validSteps,
			},
			wantErr: "255 characters",
		},
		{
			name: "description over 1024 runes",
			def: JourneyDefinition{
				Name:                 "Valid",
				Description:          new(strings.Repeat("d", 1025)),
				DefaultWindowSeconds: new(1800),
				Steps:                validSteps,
			},
			wantErr: "1024 characters",
		},
		{
			name: "non-positive window",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(0),
				Steps:                validSteps,
			},
			wantErr: "positive integer",
		},
		{
			name: "non-preset positive window preserved",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(450),
				Steps:                validSteps,
			},
		},
		{
			name: "fewer than 2 steps",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps:                []JourneyStep{{Type: JourneyStepNavigation, Value: "/a"}},
			},
			wantErr: "between 2 and 10 steps",
		},
		{
			name: "more than 10 steps",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps:                make([]JourneyStep, 11),
			},
			wantErr: "between 2 and 10 steps",
		},
		{
			name: "unsupported step type",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: "click", Value: "btn"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "unsupported type",
		},
		{
			name: "method on non-http step",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepNavigation, Value: "/a", Method: "GET"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "only http_request",
		},
		{
			name: "fromPageId on non-transition step",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepNavigation, Value: "/a", FromPageID: "/x"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "only navigation_transition",
		},
		{
			name: "navigation_transition rejects value",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepNavigationTransition, Value: "/a", FromPageID: "/a", ToPageID: "/b"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "not value",
		},
		{
			name: "http_request rejects query string",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepHTTPRequest, Value: "/api/orders?id=1"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "no query string or fragment",
		},
		{
			name: "http_request rejects protocol-relative path",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepHTTPRequest, Value: "//evil.example/api"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "route starting with '/'",
		},
		{
			name: "http_request rejects lowercase method",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepHTTPRequest, Value: "/api/orders", Method: "post"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: "uppercase HTTP method",
		},
		{
			name: "http_request accepts absolute https template",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepHTTPRequest, Value: "https://api.example.com/v1/orders", Method: "POST", ResultFilter: JourneyHTTPResultSuccess},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
		},
		{
			name: "http_request rejects invalid resultFilter",
			def: JourneyDefinition{
				Name:                 "Valid",
				DefaultWindowSeconds: new(1800),
				Steps: []JourneyStep{
					{Type: JourneyStepHTTPRequest, Value: "/api/orders", ResultFilter: "failed"},
					{Type: JourneyStepCustomEvent, Value: "done"},
				},
			},
			wantErr: `must be "all" or "success"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateJourneyDefinition(tc.def)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErr)
		})
	}
}

func TestJourneyFromAPI_SortsByPositionAndRejectsMalformed(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	t.Run("sorts out-of-order steps by position", func(t *testing.T) {
		wire := journeyAPI{
			ID:                   17,
			Name:                 "Checkout",
			DefaultWindowSeconds: 900,
			UpdatedAt:            &now,
			Steps: []journeyStepAPI{
				{Position: 3, Type: JourneyStepCustomEvent, Value: "done", IsGoal: true},
				{Position: 1, Type: JourneyStepNavigation, Value: "/cart", IsGoal: false},
				{Position: 2, Type: JourneyStepHTTPRequest, Value: "/api/pay", Method: "POST", IsGoal: false},
			},
		}
		got, err := journeyFromAPI("42", wire)
		require.NoError(t, err)
		assert.Equal(t, "17", got.ID)
		assert.Equal(t, "42", got.AppID)
		require.Len(t, got.Steps, 3)
		assert.Equal(t, "/cart", got.Steps[0].Value)
		assert.Equal(t, "/api/pay", got.Steps[1].Value)
		assert.Equal(t, JourneyHTTPResultAll, got.Steps[1].ResultFilter)
		assert.Equal(t, "done", got.Steps[2].Value)
	})

	t.Run("rejects gaps, duplicate positions, misplaced goal", func(t *testing.T) {
		badCases := []struct {
			name  string
			steps []journeyStepAPI
		}{
			{
				name: "duplicate position",
				steps: []journeyStepAPI{
					{Position: 1, Type: JourneyStepNavigation, Value: "/a"},
					{Position: 1, Type: JourneyStepNavigation, Value: "/b", IsGoal: true},
				},
			},
			{
				name: "gap in positions",
				steps: []journeyStepAPI{
					{Position: 1, Type: JourneyStepNavigation, Value: "/a"},
					{Position: 3, Type: JourneyStepNavigation, Value: "/b", IsGoal: true},
				},
			},
			{
				name: "goal not on last step",
				steps: []journeyStepAPI{
					{Position: 1, Type: JourneyStepNavigation, Value: "/a", IsGoal: true},
					{Position: 2, Type: JourneyStepNavigation, Value: "/b", IsGoal: false},
				},
			},
			{
				name: "two goals",
				steps: []journeyStepAPI{
					{Position: 1, Type: JourneyStepNavigation, Value: "/a", IsGoal: true},
					{Position: 2, Type: JourneyStepNavigation, Value: "/b", IsGoal: true},
				},
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := journeyFromAPI("42", journeyAPI{
					ID:                   17,
					Name:                 "Bad",
					DefaultWindowSeconds: 1800,
					Steps:                tc.steps,
				})
				require.Error(t, err)
			})
		}
	})
}

func TestFaroApp_DatasourceStaysHiddenFromManifestAndWrites(t *testing.T) {
	wire := faroAppAPI{ID: 42, Name: "shop", AppType: "web", Datasource: "pinot"}
	app := fromAPI(wire)
	assert.Equal(t, "pinot", app.datasource)

	manifestBytes, err := json.Marshal(app)
	require.NoError(t, err)
	assert.NotContains(t, string(manifestBytes), "datasource")

	back, err := app.toAPI()
	require.NoError(t, err)
	assert.Empty(t, back.Datasource)
}

func TestParseJourneyStepFlags(t *testing.T) {
	t.Run("parses all five step types including aliases and escaped commas", func(t *testing.T) {
		steps, err := parseJourneyStepFlags([]string{
			"type=navigation,value=/cart",
			"type=navigation_transition,from=/cart,to=/checkout",
			`type=user_action,value=buy\,now`,
			"type=http_request,value=/api/payments,method=POST,result=success",
			"type=custom_event,value=order_confirmed",
		})
		require.NoError(t, err)
		require.Len(t, steps, 5)
		assert.Equal(t, JourneyStep{Type: JourneyStepNavigation, Value: "/cart"}, steps[0])
		assert.Equal(t, JourneyStep{Type: JourneyStepNavigationTransition, FromPageID: "/cart", ToPageID: "/checkout"}, steps[1])
		assert.Equal(t, JourneyStep{Type: JourneyStepUserAction, Value: "buy,now"}, steps[2])
		assert.Equal(t, JourneyStep{Type: JourneyStepHTTPRequest, Value: "/api/payments", Method: "POST", ResultFilter: JourneyHTTPResultSuccess}, steps[3])
		assert.Equal(t, JourneyStep{Type: JourneyStepCustomEvent, Value: "order_confirmed"}, steps[4])
	})

	t.Run("rejects malformed flags", func(t *testing.T) {
		cases := []struct {
			name    string
			args    []string
			wantErr string
		}{
			{name: "too few steps", args: []string{"type=navigation,value=/a"}, wantErr: "between 2 and 10"},
			{name: "missing type", args: []string{"value=/a", "type=custom_event,value=b"}, wantErr: "type=<step-type> is required"},
			{name: "unknown key", args: []string{"type=navigation,value=/a,foo=bar", "type=custom_event,value=b"}, wantErr: `unknown --step key "foo"`},
			{name: "duplicate canonical key", args: []string{"type=http_request,value=/api/x,result=all,resultFilter=success", "type=custom_event,value=b"}, wantErr: `duplicate key "resultFilter"`},
			{name: "missing equals", args: []string{"type=navigation,/a", "type=custom_event,value=b"}, wantErr: "expected key=value"},
			{name: "invalid http method", args: []string{"type=http_request,value=/api/x,method=post", "type=custom_event,value=b"}, wantErr: "uppercase HTTP method"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, err := parseJourneyStepFlags(tc.args)
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
			})
		}
	})
}

func TestParseJourneyWindowFlag(t *testing.T) {
	secs, err := parseJourneyWindowFlag("30m")
	require.NoError(t, err)
	assert.Equal(t, 1800, secs)

	secs, err = parseJourneyWindowFlag("900")
	require.NoError(t, err)
	assert.Equal(t, 900, secs)

	secs, err = parseJourneyWindowFlag("2h")
	require.NoError(t, err)
	assert.Equal(t, 7200, secs)

	for _, bad := range []string{"", "0", "-5m", "1.5s", "abc"} {
		_, err := parseJourneyWindowFlag(bad)
		require.Error(t, err, "expected %q to fail", bad)
	}
}
