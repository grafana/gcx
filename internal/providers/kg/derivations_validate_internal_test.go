package kg

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func testSchema(kind, domain, version string, entityTypes map[string][]string, relTypes ...string) unstructured.Unstructured {
	ets := make([]any, 0, len(entityTypes))
	for name, props := range entityTypes {
		ps := make([]any, 0, len(props))
		for _, p := range props {
			ps = append(ps, map[string]any{"name": p, "type": "string"})
		}
		ets = append(ets, map[string]any{"name": name, "description": "d", "properties": ps})
	}
	rts := make([]any, 0, len(relTypes))
	for _, r := range relTypes {
		rts = append(rts, map[string]any{"name": r, "description": "d"})
	}
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": derivationsGroup + "/v1alpha1",
		"kind":       kind,
		"metadata":   map[string]any{"name": domain + "-" + version},
		"spec": map[string]any{
			"domain":            map[string]any{"name": domain, "version": version},
			"entityTypes":       ets,
			"relationshipTypes": rts,
		},
	}}
}

// testStackSchemas returns the schemas of a stack that loads the shared
// metrics/v1 schema and publishes its own checkout/v1: shared, then tenant.
func testStackSchemas() ([]unstructured.Unstructured, []unstructured.Unstructured) {
	metrics := testSchema("SystemKgSchema", "metrics", "v1", map[string][]string{"Service": {"env", "namespace"}}, "IMPLEMENTED_BY")
	entityTypes, _, _ := unstructured.NestedSlice(metrics.Object, "spec", "entityTypes")
	if service, ok := entityTypes[0].(map[string]any); ok {
		service["scopeKeys"] = []any{map[string]any{"name": "site", "type": "string"}}
	}
	_ = unstructured.SetNestedSlice(metrics.Object, entityTypes, "spec", "entityTypes")
	shared := []unstructured.Unstructured{metrics}
	tenant := []unstructured.Unstructured{testSchema("KgSchema", "checkout", "v1", map[string][]string{"Component": {"serviceName", "env"}})}
	return shared, tenant
}

// specItem returns element i of the list at key in a derivation spec.
func specItem(s map[string]any, key string, i int) map[string]any {
	list, _ := s[key].([]any)
	item, _ := list[i].(map[string]any)
	return item
}

// specAppend appends v to the list at key in a derivation spec.
func specAppend(s map[string]any, key string, v any) {
	list, _ := s[key].([]any)
	s[key] = append(list, v)
}

func testDerivation(mutate func(spec map[string]any)) *unstructured.Unstructured {
	spec := map[string]any{
		"imports": []any{
			map[string]any{"domain": "tenant/checkout", "version": "v1"},
			map[string]any{"domain": "metrics", "version": "v1"},
		},
		"relationshipType": "metrics.IMPLEMENTED_BY",
		"from":             "checkout.Component",
		"to":               "metrics.Service",
		"match": []any{
			map[string]any{"fromProperty": "serviceName", "toProperty": "name"},
			map[string]any{"fromProperty": "env", "toProperty": "env"},
		},
	}
	if mutate != nil {
		mutate(spec)
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": derivationsGroup + "/v1alpha1",
		"kind":       derivationKind,
		"metadata":   map[string]any{"name": "checkout-component-service"},
		"spec":       spec,
	}}
}

func problemStrings(problems []DerivationProblem) []string {
	out := make([]string, 0, len(problems))
	for _, p := range problems {
		out = append(out, p.Severity+": "+p.String())
	}
	return out
}

func TestValidateDerivationManifest(t *testing.T) {
	tests := []struct {
		name   string
		obj    *unstructured.Unstructured
		mutate func(shared, tenant *[]unstructured.Unstructured)
		// want are substrings, one per expected problem, in order.
		want []string
	}{
		{name: "valid", obj: testDerivation(nil)},
		{
			name: "wrong domain prefix",
			obj:  testDerivation(func(s map[string]any) { s["to"] = "infra.Service" }),
			want: []string{`error: spec.to "infra.Service": prefix "infra" is not the local name of any import; imports give the local names "checkout", "metrics"`},
		},
		{
			name: "type not declared by the imported schema",
			obj:  testDerivation(func(s map[string]any) { s["from"] = "checkout.Service" }),
			want: []string{`error: spec.from "checkout.Service": entity type Service is not declared by schema tenant/checkout/v1; Service is declared by metrics/v1; the derivation would link nothing`},
		},
		{
			name: "entity type alias",
			obj:  testDerivation(func(s map[string]any) { s["from"] = "checkout.Part" }),
			mutate: func(_, tenant *[]unstructured.Unstructured) {
				entityTypes, _, _ := unstructured.NestedSlice((*tenant)[0].Object, "spec", "entityTypes")
				if et, ok := entityTypes[0].(map[string]any); ok {
					et["aliases"] = []any{"Part"}
				}
				_ = unstructured.SetNestedSlice((*tenant)[0].Object, entityTypes, "spec", "entityTypes")
			},
			want: []string{`error: spec.from "checkout.Part": entity type Part is not declared by schema tenant/checkout/v1; Part is an alias of Component, and a derivation must name the type itself`},
		},
		{
			name: "telemetry type not declared is a warning",
			obj:  testDerivation(func(s map[string]any) { s["to"] = "metrics.Workload" }),
			want: []string{`warning: spec.to "metrics.Workload": entity type Workload is not declared by schema metrics/v1`},
		},
		{
			name: "import version not loaded",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "imports", 1)["version"] = "v2"
			}),
			want: []string{`error: spec.imports[1] "metrics/v2": schema version is not loaded; this stack has SystemKgSchema metrics at v1`},
		},
		{
			name: "tenant schema imported without tenant selector",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "imports", 0)["domain"] = "checkout"
			}),
			want: []string{`error: spec.imports[0] "checkout/v1": no SystemKgSchema for domain checkout is loaded; the stack publishes its own schema checkout, which is imported as tenant/checkout`},
		},
		{
			name: "legacy kg spelling of the telemetry domain",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "imports", 1)["domain"] = "kg"
				s["to"] = "kg.Service"
				s["relationshipType"] = "kg.IMPLEMENTED_BY"
			}),
			want: []string{`error: spec.imports[1] "kg/v1": no SystemKgSchema for domain kg is loaded; the telemetry schema is imported as metrics`},
		},
		{
			name: "imported schema not ready",
			obj:  testDerivation(nil),
			mutate: func(_, tenant *[]unstructured.Unstructured) {
				(*tenant)[0].SetLabels(map[string]string{schemaReadyLabel: "false"})
			},
			want: []string{`error: spec.imports[0] "tenant/checkout/v1": schema checkout-v1 is not ready`},
		},
		{
			name: "imported schema being deleted",
			obj:  testDerivation(nil),
			mutate: func(_, tenant *[]unstructured.Unstructured) {
				now := metav1.Now()
				(*tenant)[0].SetDeletionTimestamp(&now)
			},
			want: []string{`error: spec.imports[0] "tenant/checkout/v1": schema checkout-v1 is being deleted`},
		},
		{
			name: "undeclared match property",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "match", 0)["fromProperty"] = "service_name"
			}),
			want: []string{`warning: spec.match[0].fromProperty "service_name": checkout.Component declares no property service_name (declared: env, name, serviceName)`},
		},
		{
			name: "scope keys count as declared",
			obj: testDerivation(func(s map[string]any) {
				specAppend(s, "match", map[string]any{"fromProperty": "env2", "toProperty": "site"})
			}),
			want: []string{`warning: spec.match[2].fromProperty "env2"`},
		},
		{
			name: "matchIfBothMissing true with a strict pair",
			obj: testDerivation(func(s map[string]any) {
				specAppend(s, "match", map[string]any{"fromProperty": "name", "toProperty": "site", "matchIfBothMissing": true})
			}),
		},
		{
			name: "matchIfBothMissing true without a strict pair",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "match", 0)["matchIfBothMissing"] = true
			}),
			want: []string{`error: spec.match[0].matchIfBothMissing "serviceName=name": is true on a pair that is not a scope-key pair, and no pair is strict; ` +
				`the derivation would join all entities that lack every match property. Make a pair that identifies the entity, such as name, strict`},
		},
		{
			name: "matchIfBothMissing with the wrong case does not count",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "match", 0)["matchIfBothMissing"] = true
				specItem(s, "match", 1)["matchifbothmissing"] = false
			}),
			want: []string{`error: spec.match[0].matchIfBothMissing "serviceName=name": is true on a pair that is not a scope-key pair, and no pair is strict`},
		},
		{
			name: "matchIfBothMissing true on a pair with one scope key needs a strict pair",
			obj: testDerivation(func(s map[string]any) {
				s["match"] = []any{
					map[string]any{"fromProperty": "serviceName", "toProperty": "env", "matchIfBothMissing": true},
				}
			}),
			want: []string{`error: spec.match[0].matchIfBothMissing "serviceName=env": is true on a pair that is not a scope-key pair, and no pair is strict`},
		},
		{
			name: "matchIfBothMissing false makes a legacy pair strict",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "match", 0)["matchIfBothMissing"] = true
				specItem(s, "match", 1)["matchIfBothMissing"] = false
			}),
		},
		{
			name: "matchIfBothMissing true on scope-key pairs needs no strict pair",
			obj: testDerivation(func(s map[string]any) {
				s["match"] = []any{
					map[string]any{"fromProperty": "env", "toProperty": "env"},
					map[string]any{"fromProperty": "cluster", "toProperty": "cluster", "matchIfBothMissing": true},
				}
			}),
			// The undeclared cluster property does not get "never linked":
			// entities that both lack it are linked.
			want: []string{
				`warning: spec.match[1].fromProperty "cluster": checkout.Component declares no property cluster (declared: env, name, serviceName); entities without it link only to entities without cluster`,
				`warning: spec.match[1].toProperty "cluster": metrics.Service declares no property cluster (declared: env, name, namespace, site); entities without it link only to entities without cluster`,
			},
		},
		{
			name: "undeclared legacy scope property links entities that both lack it",
			obj: testDerivation(func(s map[string]any) {
				specAppend(s, "match", map[string]any{"fromProperty": "site", "toProperty": "site"})
			}),
			want: []string{`warning: spec.match[2].fromProperty "site": checkout.Component declares no property site (declared: env, name, serviceName); entities without it link only to entities without site`},
		},
		{
			name: "undeclared property with matchIfBothMissing false is never linked",
			obj: testDerivation(func(s map[string]any) {
				specAppend(s, "match", map[string]any{"fromProperty": "cluster", "toProperty": "name", "matchIfBothMissing": false})
			}),
			want: []string{`warning: spec.match[2].fromProperty "cluster": checkout.Component declares no property cluster (declared: env, name, serviceName); entities without it are never linked`},
		},
		{
			name: "matchIfBothMissing of the wrong type",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "match", 0)["matchIfBothMissing"] = "yes"
			}),
			want: []string{`error: spec: does not match the KgRelationDerivation spec`},
		},
		{
			name: "undeclared relationship type",
			obj:  testDerivation(func(s map[string]any) { s["relationshipType"] = "metrics.CALLS" }),
			want: []string{`warning: spec.relationshipType "metrics.CALLS": relationship type CALLS is not declared by schema metrics/v1`},
		},
		{
			name: "both endpoints telemetry",
			obj: testDerivation(func(s map[string]any) {
				s["from"] = "metrics.Service"
				s["match"] = []any{map[string]any{"fromProperty": "name", "toProperty": "name"}}
			}),
			want: []string{`error: spec.from "metrics.Service": and spec.to "metrics.Service" are both in the default (metrics) domain`},
		},
		{
			name: "unqualified reference",
			obj:  testDerivation(func(s map[string]any) { s["from"] = "Component" }),
			want: []string{`error: spec.from "Component": must be a qualified entity type`},
		},
		{
			name: "duplicate local name",
			obj: testDerivation(func(s map[string]any) {
				specAppend(s, "imports", map[string]any{"domain": "checkout", "version": "v1"})
			}),
			want: []string{
				`error: spec.imports[2] "checkout": two imports share this local name; give one of them an alias`,
				`error: spec.imports[2] "checkout/v1": no SystemKgSchema for domain checkout is loaded`,
			},
		},
		{
			name: "alias resolves",
			obj: testDerivation(func(s map[string]any) {
				specItem(s, "imports", 0)["alias"] = "shop"
				s["from"] = "shop.Component"
			}),
		},
		{
			name: "empty and duplicate match",
			obj: testDerivation(func(s map[string]any) {
				s["match"] = []any{
					map[string]any{"fromProperty": "env", "toProperty": "env"},
					map[string]any{"fromProperty": "env", "toProperty": ""},
				}
			}),
			want: []string{`error: spec.match[1].toProperty: is required`, `error: spec.match[1].fromProperty "env": is used by more than one pair`},
		},
		{
			name: "system kind refused",
			obj: func() *unstructured.Unstructured {
				o := testDerivation(nil)
				o.SetKind(systemDerivationKind)
				return o
			}(),
			want: []string{`error: kind "SystemKgRelationDerivation": this command manages the stack's own KgRelationDerivation`},
		},
		{
			name: "spec of the wrong shape",
			obj:  testDerivation(func(s map[string]any) { s["match"] = "name=name" }),
			want: []string{`error: spec: does not match the KgRelationDerivation spec`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			shared, tenant := testStackSchemas()
			if tc.mutate != nil {
				tc.mutate(&shared, &tenant)
			}
			got := problemStrings(validateDerivationManifest(tc.obj, newDerivationSchemas(shared, tenant)))
			require.Len(t, got, len(tc.want), "problems: %q", got)
			for i, want := range tc.want {
				assert.Contains(t, got[i], want)
			}
		})
	}
}

func TestValidateDerivationManifestWithoutSchemas(t *testing.T) {
	// Without schemas only the manifest's own problems are reported.
	obj := testDerivation(func(s map[string]any) { s["from"] = "checkout.Service" })
	assert.Empty(t, validateDerivationManifest(obj, nil))

	obj = testDerivation(func(s map[string]any) { s["from"] = "infra.Service" })
	got := problemStrings(validateDerivationManifest(obj, nil))
	require.Len(t, got, 1)
	assert.Contains(t, got[0], `prefix "infra"`)

	// The strict-pair rule needs only the manifest.
	obj = testDerivation(func(s map[string]any) { specItem(s, "match", 0)["matchIfBothMissing"] = true })
	got = problemStrings(validateDerivationManifest(obj, nil))
	require.Len(t, got, 1)
	assert.Contains(t, got[0], `spec.match[0].matchIfBothMissing "serviceName=name": is true on a pair that is not a scope-key pair`)
}

func TestCheckDerivationCount(t *testing.T) {
	existing := make([]string, 0, maxDerivationsPerStack)
	for i := range maxDerivationsPerStack {
		existing = append(existing, "d"+string(rune('a'+i)))
	}
	assert.Empty(t, checkDerivationCount("da", existing), "updating an existing one changes nothing")

	got := checkDerivationCount("zz", existing)
	require.Len(t, got, 1)
	assert.Contains(t, got[0].Message, "this one will not run")

	got = checkDerivationCount("aa", existing)
	require.Len(t, got, 1)
	assert.Contains(t, got[0].Message, "dt will stop running")
	assert.True(t, strings.HasPrefix(got[0].Message, "the stack will have 21 derivations"))
}
