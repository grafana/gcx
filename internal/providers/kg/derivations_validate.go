package kg

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
)

// Client-side checks for KgRelationDerivation manifests.
//
// The kg-atlas admission webhook checks a derivation on its own: grammar,
// that every reference prefix is an import's local name, unique imports and
// match pairs. It does not read other resources, so it admits a derivation
// that imports a schema version the stack has not loaded, or that names a
// type the imported schema does not declare. The model-builder then skips the
// derivation, or compiles a join that matches no entity, and the resource has
// no status to say so. These checks read the loaded schemas and report those
// problems before the push.
//
// The intra-resource checks mirror the model-builder's RelationDerivationCompiler
// and DerivationImports (asserts-adi), so a derivation that passes here is not
// skipped for a reason the manifest alone decides.

const (
	derivationsGroup       = "kgatlas.ext.grafana.app"
	derivationKind         = "KgRelationDerivation"
	systemDerivationKind   = "SystemKgRelationDerivation"
	derivationsResource    = "kgrelationderivations"
	tenantSchemasResource  = "kgschemas"
	sharedSchemasResource  = "systemkgschemas"
	schemaReadyLabel       = "kg.grafana.app/ready"
	tenantImportSelector   = "tenant/"
	maxDerivationsPerStack = 20 // TenantDerivedRelationRuleSource.MAX_DERIVATIONS
	maxMatchPairs          = 8  // TenantDerivedRelationRuleSource.MAX_MATCH_PAIRS
)

// The kg-atlas grammar (kinds/common.cue), which the model-builder also
// applies to stored derivations (KgSchemaPatterns).
var (
	reDerivationImportDomain = regexp.MustCompile(`^(tenant/)?[a-z][a-z0-9]*$`)
	reDerivationDomainName   = regexp.MustCompile(`^[a-z][a-z0-9]*$`)
	reDerivationVersion      = regexp.MustCompile(`^v[0-9]+(alpha[0-9]+|beta[0-9]+)?$`)
	reDerivationEntityRef    = regexp.MustCompile(`^[a-z][a-z0-9]*\.[A-Z][A-Za-z0-9]*$`)
	reDerivationRelRef       = regexp.MustCompile(`^[a-z][a-z0-9]*\.[A-Z][A-Z0-9_]*$`)
	reDerivationProperty     = regexp.MustCompile(`^[a-z][A-Za-z0-9_]*$`)
)

// isDefaultDomain reports whether domain is the default (telemetry) domain:
// metrics, or its legacy spelling kg (KGDomain.isDefault).
func isDefaultDomain(domain string) bool {
	return domain == "metrics" || domain == "kg"
}

// Problem severities. An error makes push refuse the manifest unless
// --skip-validation is set; a warning is reported and the push goes ahead.
const (
	severityError   = "error"
	severityWarning = "warning"
)

// DerivationProblem is one finding about a derivation manifest. Field is the
// manifest path and Reference the value that fails, for example spec.from and
// infra.Service.
type DerivationProblem struct {
	Severity  string `json:"severity" yaml:"severity"`
	Field     string `json:"field" yaml:"field"`
	Reference string `json:"reference,omitempty" yaml:"reference,omitempty"`
	Message   string `json:"message" yaml:"message"`
}

func (p DerivationProblem) String() string {
	if p.Reference != "" {
		return fmt.Sprintf("%s %q: %s", p.Field, p.Reference, p.Message)
	}
	return fmt.Sprintf("%s: %s", p.Field, p.Message)
}

type derivationImport struct {
	Domain  string `json:"domain"`
	Version string `json:"version"`
	Alias   string `json:"alias,omitempty"`
}

// localName is the prefix references use for the import: its alias, or its
// domain without the tenant/ selector (SchemaImportTable.localName).
func (i derivationImport) localName() string {
	if i.Alias != "" {
		return i.Alias
	}
	return strings.TrimPrefix(i.Domain, tenantImportSelector)
}

type derivationMatchPair struct {
	FromProperty string `json:"fromProperty"`
	ToProperty   string `json:"toProperty"`
	// MatchIfBothMissing has three states (kg-atlas ADR-0031). True: two
	// entities that both lack the property match. False: a missing value
	// never matches. Nil: the legacy null rule applies.
	MatchIfBothMissing *bool `json:"matchIfBothMissing,omitempty"`
}

// isLegacyNullKey reports whether p is a property of the legacy null rule: a
// pair without matchIfBothMissing matches two missing values only when both
// of its properties are env, site or namespace (kg-atlas ADR-0031).
func isLegacyNullKey(p string) bool {
	switch p {
	case "env", "site", "namespace":
		return true
	}
	return false
}

// isScopeKey reports whether p is a Knowledge Graph scope key
// (KGScope.SCOPE_KEYS in asserts-adi). A pair of two scope keys needs no
// strict pair.
func isScopeKey(p string) bool {
	switch p {
	case "env", "site", "namespace", "deployment_environment_name", "service_namespace", "cluster", "k8s_namespace", "account":
		return true
	}
	return false
}

// matchesBothMissing reports whether p matches two entities that both lack
// its properties.
func (p derivationMatchPair) matchesBothMissing() bool {
	if p.MatchIfBothMissing != nil {
		return *p.MatchIfBothMissing
	}
	return isLegacyNullKey(p.FromProperty) && isLegacyNullKey(p.ToProperty)
}

// isScopeKeyPair reports whether both properties of p are scope keys.
func (p derivationMatchPair) isScopeKeyPair() bool {
	return isScopeKey(p.FromProperty) && isScopeKey(p.ToProperty)
}

// setsMatchIfBothMissing reports whether p sets matchIfBothMissing: true.
func (p derivationMatchPair) setsMatchIfBothMissing() bool {
	return p.MatchIfBothMissing != nil && *p.MatchIfBothMissing
}

type derivationSpec struct {
	Imports          []derivationImport    `json:"imports"`
	RelationshipType string                `json:"relationshipType"`
	From             string                `json:"from"`
	To               string                `json:"to"`
	Match            []derivationMatchPair `json:"match"`
}

// loadedSchema is one schema version the stack serves.
type loadedSchema struct {
	canonicalDomain string // shared name, or tenant/<name>
	version         string
	resourceName    string
	kind            string
	terminating     bool
	notReady        bool
	entityTypes     map[string]map[string]bool // type -> declared property names
	relTypes        map[string]bool
	// typeAliases maps an entity type alias to its type. A derivation must
	// name the type: the Knowledge Graph uses from and to as graph labels.
	typeAliases map[string]string
}

// derivationSchemas indexes the loaded schemas by canonical domain and version.
type derivationSchemas struct {
	byDomain map[string]map[string]*loadedSchema
}

// newDerivationSchemas indexes SystemKgSchema (shared) and KgSchema (the
// stack's own) objects. A KgSchema's canonical domain is tenant/<name>, as a
// derivation imports it.
func newDerivationSchemas(shared, tenant []unstructured.Unstructured) *derivationSchemas {
	s := &derivationSchemas{byDomain: map[string]map[string]*loadedSchema{}}
	for i := range shared {
		s.add(&shared[i], "")
	}
	for i := range tenant {
		s.add(&tenant[i], tenantImportSelector)
	}
	return s
}

func (s *derivationSchemas) add(obj *unstructured.Unstructured, prefix string) {
	name, _, _ := unstructured.NestedString(obj.Object, "spec", "domain", "name")
	version, _, _ := unstructured.NestedString(obj.Object, "spec", "domain", "version")
	if name == "" || version == "" {
		return
	}
	ls := &loadedSchema{
		canonicalDomain: prefix + name,
		version:         version,
		resourceName:    obj.GetName(),
		kind:            obj.GetKind(),
		terminating:     obj.GetDeletionTimestamp() != nil,
		notReady:        obj.GetLabels()[schemaReadyLabel] == "false",
		entityTypes:     map[string]map[string]bool{},
		relTypes:        map[string]bool{},
		typeAliases:     map[string]string{},
	}
	entityTypes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "entityTypes")
	for _, raw := range entityTypes {
		et, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		typeName, _ := et["name"].(string)
		if typeName == "" {
			continue
		}
		// Every entity has a name; scope keys and properties are declared.
		props := map[string]bool{"name": true}
		for _, key := range []string{"scopeKeys", "properties"} {
			list, _ := et[key].([]any)
			for _, p := range list {
				if pm, ok := p.(map[string]any); ok {
					if pn, _ := pm["name"].(string); pn != "" {
						props[pn] = true
					}
				}
			}
		}
		ls.entityTypes[typeName] = props
		aliases, _ := et["aliases"].([]any)
		for _, a := range aliases {
			if alias, _ := a.(string); alias != "" {
				ls.typeAliases[alias] = typeName
			}
		}
	}
	relTypes, _, _ := unstructured.NestedSlice(obj.Object, "spec", "relationshipTypes")
	for _, raw := range relTypes {
		if rt, ok := raw.(map[string]any); ok {
			if rn, _ := rt["name"].(string); rn != "" {
				ls.relTypes[rn] = true
			}
		}
	}
	if s.byDomain[ls.canonicalDomain] == nil {
		s.byDomain[ls.canonicalDomain] = map[string]*loadedSchema{}
	}
	s.byDomain[ls.canonicalDomain][version] = ls
}

func (s *derivationSchemas) versions(domain string) []string {
	versions := make([]string, 0, len(s.byDomain[domain]))
	for v := range s.byDomain[domain] {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	return versions
}

// declaring returns the loaded, usable schemas that declare entity type name,
// as domain/version, for a hint when a reference names the wrong domain.
func (s *derivationSchemas) declaring(typeName string) []string {
	var out []string
	for domain, byVersion := range s.byDomain {
		for version, ls := range byVersion {
			if _, ok := ls.entityTypes[typeName]; ok && !ls.terminating && !ls.notReady {
				out = append(out, domain+"/"+version)
			}
		}
	}
	sort.Strings(out)
	return out
}

// validateDerivationManifest checks one manifest. With schemas nil it runs
// only the checks the manifest alone decides.
func validateDerivationManifest(obj *unstructured.Unstructured, schemas *derivationSchemas) []DerivationProblem {
	c := &derivationChecker{}
	if !c.checkEnvelope(obj) {
		return c.problems
	}
	spec, err := decodeDerivationSpec(obj)
	if err != nil {
		c.errorf("spec", "", "%v", err)
		return c.problems
	}
	c.spec = spec
	c.checkImports()
	c.relType = c.resolve("spec.relationshipType", spec.RelationshipType, reDerivationRelRef, "relationship type", "metrics.RUNS_ON")
	c.from = c.resolve("spec.from", spec.From, reDerivationEntityRef, "entity type", "metrics.Service")
	c.to = c.resolve("spec.to", spec.To, reDerivationEntityRef, "entity type", "metrics.Service")
	if c.from.ok && c.to.ok && isDefaultDomain(c.from.imp.Domain) && isDefaultDomain(c.to.imp.Domain) {
		c.errorf("spec.from", spec.From, "and spec.to %q are both in the default (metrics) domain; the Knowledge Graph builds telemetry-to-telemetry relationships from model rules, not derivations", spec.To)
	}
	c.checkMatch()
	if schemas != nil {
		c.checkAgainstSchemas(schemas)
	}
	return c.problems
}

// resolvedRef is a reference whose prefix resolved to an import.
type resolvedRef struct {
	imp  derivationImport
	name string
	ok   bool
}

type derivationChecker struct {
	spec     derivationSpec
	byLocal  map[string]derivationImport
	relType  resolvedRef
	from, to resolvedRef
	problems []DerivationProblem
}

func (c *derivationChecker) errorf(field, ref, format string, args ...any) {
	c.problems = append(c.problems, DerivationProblem{Severity: severityError, Field: field, Reference: ref, Message: fmt.Sprintf(format, args...)})
}

func (c *derivationChecker) warnf(field, ref, format string, args ...any) {
	c.problems = append(c.problems, DerivationProblem{Severity: severityWarning, Field: field, Reference: ref, Message: fmt.Sprintf(format, args...)})
}

// checkDerivationEnvelope checks only kind and apiVersion group, which push
// enforces even with --skip-validation.
func checkDerivationEnvelope(obj *unstructured.Unstructured) []DerivationProblem {
	c := &derivationChecker{}
	c.checkEnvelope(obj)
	return slices.DeleteFunc(c.problems, func(p DerivationProblem) bool { return p.Field == "metadata.name" })
}

// checkEnvelope checks kind, apiVersion and name. It returns false when the
// manifest is not a KgRelationDerivation, so its spec is not checked.
func (c *derivationChecker) checkEnvelope(obj *unstructured.Unstructured) bool {
	if kind := obj.GetKind(); kind != derivationKind {
		if kind == systemDerivationKind {
			c.errorf("kind", kind, "this command manages the stack's own %s; %s is shared across stacks and managed by Grafana", derivationKind, systemDerivationKind)
		} else {
			c.errorf("kind", kind, "must be %s", derivationKind)
		}
		return false
	}
	if group, _, found := strings.Cut(obj.GetAPIVersion(), "/"); !found || group != derivationsGroup {
		c.errorf("apiVersion", obj.GetAPIVersion(), "must be %s/<version>, for example %s/v1alpha1", derivationsGroup, derivationsGroup)
	}
	if obj.GetName() == "" {
		c.errorf("metadata.name", "", "is required")
	}
	return true
}

// checkImports mirrors DerivationImports.read and kg-atlas
// CheckImportUniqueness, and builds the local-name table.
func (c *derivationChecker) checkImports() {
	c.byLocal = map[string]derivationImport{}
	domains := map[string]bool{}
	for i, imp := range c.spec.Imports {
		field := fmt.Sprintf("spec.imports[%d]", i)
		switch {
		case imp.Domain == "" || imp.Version == "":
			c.errorf(field, "", "an import needs both domain and version")
			continue
		case !reDerivationImportDomain.MatchString(imp.Domain):
			c.errorf(field+".domain", imp.Domain, "must be a domain name (a lowercase letter, then lowercase letters or digits), optionally prefixed with tenant/")
			continue
		case imp.Alias != "" && !reDerivationDomainName.MatchString(imp.Alias):
			c.errorf(field+".alias", imp.Alias, "must be a plain domain name (a lowercase letter, then lowercase letters or digits)")
			continue
		case domains[imp.Domain]:
			c.errorf(field+".domain", imp.Domain, "is imported more than once; import each domain at one version")
			continue
		}
		if !reDerivationVersion.MatchString(imp.Version) {
			c.errorf(field+".version", imp.Version, "must be a version such as v1, v2alpha1 or v1beta2")
		}
		domains[imp.Domain] = true
		if _, dup := c.byLocal[imp.localName()]; dup {
			c.errorf(field, imp.localName(), "two imports share this local name; give one of them an alias")
			continue
		}
		c.byLocal[imp.localName()] = imp
	}
}

// resolve checks a reference's grammar and that its prefix is an import's
// local name, never a domain.
func (c *derivationChecker) resolve(field, ref string, pattern *regexp.Regexp, what, example string) resolvedRef {
	if ref == "" {
		c.errorf(field, "", "is required")
		return resolvedRef{}
	}
	if !pattern.MatchString(ref) {
		c.errorf(field, ref, "must be a qualified %s, <import>.<Name>, for example %s", what, example)
		return resolvedRef{}
	}
	prefix, name, _ := strings.Cut(ref, ".")
	imp, ok := c.byLocal[prefix]
	if !ok {
		c.errorf(field, ref, "prefix %q is not the local name of any import; imports give the local names %s", prefix, quotedKeys(c.byLocal))
		return resolvedRef{}
	}
	return resolvedRef{imp: imp, name: name, ok: true}
}

func (c *derivationChecker) checkMatch() {
	switch {
	case len(c.spec.Match) == 0:
		c.errorf("spec.match", "", "needs at least one pair; a derivation without match pairs would join every entity of both types")
	case len(c.spec.Match) > maxMatchPairs:
		c.errorf("spec.match", "", "has %d pairs; the Knowledge Graph skips a derivation with more than %d", len(c.spec.Match), maxMatchPairs)
	}
	seenFrom := map[string]bool{}
	for i, pair := range c.spec.Match {
		field := fmt.Sprintf("spec.match[%d]", i)
		for _, side := range []struct{ key, value string }{{"fromProperty", pair.FromProperty}, {"toProperty", pair.ToProperty}} {
			switch {
			case side.value == "":
				c.errorf(field+"."+side.key, "", "is required")
			case !reDerivationProperty.MatchString(side.value):
				c.errorf(field+"."+side.key, side.value, "must be a property name: a lowercase letter, then letters, digits or underscores")
			}
		}
		if pair.FromProperty != "" {
			if seenFrom[pair.FromProperty] {
				c.errorf(field+".fromProperty", pair.FromProperty, "is used by more than one pair")
			}
			seenFrom[pair.FromProperty] = true
		}
	}
	c.checkStrictPair()
}

// checkStrictPair mirrors the kg-atlas rule under "Strict pairs" (ADR-0031).
// If a pair that is not a scope-key pair sets matchIfBothMissing: true, at
// least one pair must be strict: a missing value on it never matches.
// Without a strict pair, all the entities that lack every match property join
// each other.
func (c *derivationChecker) checkStrictPair() {
	first := -1
	for i, pair := range c.spec.Match {
		if !pair.matchesBothMissing() {
			return // a strict pair
		}
		if first < 0 && pair.setsMatchIfBothMissing() && !pair.isScopeKeyPair() {
			first = i
		}
	}
	if first < 0 {
		return
	}
	pair := c.spec.Match[first]
	c.errorf(fmt.Sprintf("spec.match[%d].matchIfBothMissing", first), pair.FromProperty+"="+pair.ToProperty,
		"is true on a pair that is not a scope-key pair, and no pair is strict; the derivation would join all entities that lack every match property. "+
			"Make a pair that identifies the entity, such as name, strict: add it without matchIfBothMissing, or set matchIfBothMissing: false on it")
}

// checkAgainstSchemas runs the cross-resource checks: imports loaded and
// usable, types declared, match properties declared.
func (c *derivationChecker) checkAgainstSchemas(schemas *derivationSchemas) {
	usable := c.checkImportsLoaded(schemas)
	fromProps := c.checkEntity(schemas, usable, "spec.from", c.spec.From, c.from)
	toProps := c.checkEntity(schemas, usable, "spec.to", c.spec.To, c.to)
	if c.relType.ok {
		if ls := usable[c.relType.imp.localName()]; ls != nil && !ls.relTypes[c.relType.name] {
			c.warnf("spec.relationshipType", c.spec.RelationshipType, "relationship type %s is not declared by schema %s/%s", c.relType.name, ls.canonicalDomain, ls.version)
		}
	}
	for i, pair := range c.spec.Match {
		field := fmt.Sprintf("spec.match[%d]", i)
		if fromProps != nil && pair.FromProperty != "" && !fromProps[pair.FromProperty] {
			c.warnf(field+".fromProperty", pair.FromProperty, "%s declares no property %s (declared: %s); %s", c.spec.From, pair.FromProperty, sortedKeys(fromProps), missingEffect(pair, pair.ToProperty))
		}
		if toProps != nil && pair.ToProperty != "" && !toProps[pair.ToProperty] {
			c.warnf(field+".toProperty", pair.ToProperty, "%s declares no property %s (declared: %s); %s", c.spec.To, pair.ToProperty, sortedKeys(toProps), missingEffect(pair, pair.FromProperty))
		}
	}
}

// missingEffect says what occurs to an entity that lacks a property of pair.
// If the pair matches two missing values (matchIfBothMissing: true, or the
// legacy null rule), such an entity still links to an entity that also lacks
// the property on the other side.
func missingEffect(pair derivationMatchPair, other string) string {
	if pair.matchesBothMissing() {
		return "entities without it link only to entities without " + other
	}
	return "entities without it are never linked"
}

// checkImportsLoaded reports imports the stack has not loaded at their
// version, or that are not ready or are being deleted, and returns the usable
// schemas by local name.
func (c *derivationChecker) checkImportsLoaded(schemas *derivationSchemas) map[string]*loadedSchema {
	usable := map[string]*loadedSchema{}
	for i, imp := range c.spec.Imports {
		if imp.Domain == "" || imp.Version == "" {
			continue
		}
		field := fmt.Sprintf("spec.imports[%d]", i)
		ref := imp.Domain + "/" + imp.Version
		ls := schemas.byDomain[imp.Domain][imp.Version]
		switch {
		case ls == nil:
			c.reportMissingImport(schemas, field, ref, imp)
		case ls.terminating:
			c.errorf(field, ref, "schema %s is being deleted", ls.resourceName)
		case ls.notReady:
			c.errorf(field, ref, "schema %s is not ready (label %s=false); check its imports", ls.resourceName, schemaReadyLabel)
		default:
			usable[imp.localName()] = ls
		}
	}
	return usable
}

func (c *derivationChecker) reportMissingImport(schemas *derivationSchemas, field, ref string, imp derivationImport) {
	kind := "SystemKgSchema"
	if strings.HasPrefix(imp.Domain, tenantImportSelector) {
		kind = "KgSchema"
	}
	if versions := schemas.versions(imp.Domain); len(versions) > 0 {
		c.errorf(field, ref, "schema version is not loaded; this stack has %s %s at %s", kind, imp.Domain, strings.Join(versions, ", "))
		return
	}
	hint := ""
	if imp.Domain != "metrics" && isDefaultDomain(imp.Domain) && len(schemas.byDomain["metrics"]) > 0 {
		// The Knowledge Graph checks an import by the domain as written, so
		// the legacy spelling kg does not resolve to the metrics schema.
		hint = "; the telemetry schema is imported as metrics"
	} else if !strings.HasPrefix(imp.Domain, tenantImportSelector) && len(schemas.byDomain[tenantImportSelector+imp.Domain]) > 0 {
		hint = fmt.Sprintf("; the stack publishes its own schema %s, which is imported as tenant/%s", imp.Domain, imp.Domain)
	}
	c.errorf(field, ref, "no %s for domain %s is loaded%s", kind, imp.Domain, hint)
}

// checkEntity reports an entity type its schema does not declare, and
// returns the declared property names when it is declared.
func (c *derivationChecker) checkEntity(schemas *derivationSchemas, usable map[string]*loadedSchema, field, ref string, r resolvedRef) map[string]bool {
	if !r.ok {
		return nil
	}
	ls := usable[r.imp.localName()]
	if ls == nil {
		return nil // already reported against the import
	}
	if props, declared := ls.entityTypes[r.name]; declared {
		return props
	}
	hint := ""
	if canonical, ok := ls.typeAliases[r.name]; ok {
		hint = fmt.Sprintf("; %s is an alias of %s, and a derivation must name the type itself", r.name, canonical)
	} else if others := schemas.declaring(r.name); len(others) > 0 {
		hint = fmt.Sprintf("; %s is declared by %s", r.name, strings.Join(others, ", "))
	}
	msg := fmt.Sprintf("entity type %s is not declared by schema %s/%s%s", r.name, ls.canonicalDomain, ls.version, hint)
	if isDefaultDomain(r.imp.Domain) {
		// Custom model rules can add telemetry types that the shared
		// metrics schema does not list.
		c.warnf(field, ref, "%s; the derivation links nothing unless the stack's model rules create this type", msg)
		return nil
	}
	c.errorf(field, ref, "%s; the derivation would link nothing", msg)
	return nil
}

// checkDerivationCount warns when name falls outside the derivations the
// Knowledge Graph applies: the first maxDerivationsPerStack by name.
func checkDerivationCount(name string, existing []string) []DerivationProblem {
	names := slices.Clone(existing)
	if !slices.Contains(names, name) {
		names = append(names, name)
	}
	if len(names) <= maxDerivationsPerStack {
		return nil
	}
	sort.Strings(names)
	idx := slices.Index(names, name)
	if idx >= maxDerivationsPerStack {
		return []DerivationProblem{{Severity: severityWarning, Field: "metadata.name", Reference: name,
			Message: fmt.Sprintf("the stack has %d derivations and the Knowledge Graph applies only the first %d by name; this one will not run", len(names), maxDerivationsPerStack)}}
	}
	return []DerivationProblem{{Severity: severityWarning, Field: "metadata.name", Reference: name,
		Message: fmt.Sprintf("the stack will have %d derivations and the Knowledge Graph applies only the first %d by name; %s will stop running", len(names), maxDerivationsPerStack, strings.Join(names[maxDerivationsPerStack:], ", "))}}
}

func decodeDerivationSpec(obj *unstructured.Unstructured) (derivationSpec, error) {
	raw, ok := obj.Object["spec"]
	if !ok || raw == nil {
		return derivationSpec{}, errors.New("is required")
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return derivationSpec{}, err
	}
	var spec derivationSpec
	// Case-sensitive, as the API server reads it: a key such as
	// matchifbothmissing must not count as matchIfBothMissing.
	if err := utiljson.Unmarshal(data, &spec); err != nil {
		return derivationSpec{}, fmt.Errorf("does not match the KgRelationDerivation spec: %w", err)
	}
	return spec, nil
}

func hasErrors(problems []DerivationProblem) bool {
	return slices.ContainsFunc(problems, func(p DerivationProblem) bool { return p.Severity == severityError })
}

func quotedKeys[V any](m map[string]V) string {
	if len(m) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, fmt.Sprintf("%q", k))
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}

func sortedKeys(m map[string]bool) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ", ")
}
