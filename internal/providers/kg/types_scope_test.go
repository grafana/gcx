package kg_test

import (
	"encoding/json"
	"testing"

	"github.com/grafana/gcx/internal/providers/kg"
	kgquery "github.com/grafana/gcx/internal/query/kg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The KG API can return scope values that are not strings, for example a
// numeric env. Decoding must not fail on them.
const nonStringScope = `{"type":"Pod","name":"p","scope":{` +
	`"env":1,"site":"eu","big":12345678901,"ratio":0.5,"on":true,"obj":{"a":1},"none":null}}`

func TestScope_DecodesNonStringValues(t *testing.T) {
	wantScope := map[string]string{
		"env":   "1",
		"site":  "eu",
		"big":   "12345678901",
		"ratio": "0.5",
		"on":    "true",
		"obj":   `{"a":1}`,
	}
	t.Run("SearchResult", func(t *testing.T) {
		var r kg.SearchResult
		require.NoError(t, json.Unmarshal([]byte(nonStringScope), &r))
		assert.Equal(t, wantScope, map[string]string(r.Scope))
	})
	t.Run("GraphEntity", func(t *testing.T) {
		var e kg.GraphEntity
		require.NoError(t, json.Unmarshal([]byte(nonStringScope), &e))
		assert.Equal(t, wantScope, map[string]string(e.Scope))
	})
	t.Run("AssertionTimeline", func(t *testing.T) {
		var a kg.AssertionTimeline
		require.NoError(t, json.Unmarshal([]byte(nonStringScope), &a))
		assert.Equal(t, wantScope, map[string]string(a.Scope))
	})
	t.Run("query Entity", func(t *testing.T) {
		var e kgquery.Entity
		require.NoError(t, json.Unmarshal([]byte(nonStringScope), &e))
		assert.Equal(t, wantScope, map[string]string(e.Scope))
	})
	t.Run("SearchResult page", func(t *testing.T) {
		var page struct {
			Data struct {
				Entities []kg.SearchResult `json:"entities"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(`{"data":{"entities":[`+nonStringScope+`]}}`), &page))
		require.Len(t, page.Data.Entities, 1)
		assert.Equal(t, "1", page.Data.Entities[0].Scope["env"])
	})
}

func TestScope_RejectsNonObject(t *testing.T) {
	var r kg.SearchResult
	require.Error(t, json.Unmarshal([]byte(`{"scope":"env=prod"}`), &r))
}
