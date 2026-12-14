package adapter

import (
	"context"
	"encoding/json"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/grafana-app-sdk/logging"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// RegistryAccess is the subset of discovery.Registry needed for adapter registration.
type RegistryAccess interface {
	RegisterAdapter(factory Factory, desc resources.Descriptor, aliases []string)
}

// Registration holds a pre-resolved adapter factory with its descriptor and aliases.
// Populated lazily by calling the factory once to extract descriptor metadata.
type Registration struct {
	Factory               Factory
	Descriptor            resources.Descriptor
	Aliases               []string
	GroupAliases          []string // Compatibility groups, not additional resource types.
	GVK                   schema.GroupVersionKind
	Schema                func() json.RawMessage         // Required, non-nil: returns the JSON Schema for this resource type (per ARCHITECTURE.md § Rules). Called on demand, so schemas cost nothing at start-up.
	Example               json.RawMessage                // Example manifest (YAML-compatible JSON, per ARCHITECTURE.md § Rules). Required for writable resources; MAY be nil for read-only ones.
	Operations            map[string]agent.OperationHint // Agent metadata: per-operation token cost and hint, keyed by "get", "push", "pull", "delete".
	CheckMutation         func(operation string) error   // Optional config-free refusal before mutation reads or adapter initialization.
	RetainLocalDuplicates bool                           // Opt-in for batch identity planning that must see every same-name local envelope.
	// PullStripFields lists spec keys removed only from saved pull manifests.
	PullStripFields []string
	URLTemplate     string // URL path template for deep links (e.g., "/a/grafana-slo-app/slo/{name}"). Empty means no deep link.
}

// registrations holds all adapter registrations collected from providers.
//
//nolint:gochecknoglobals // Self-registration pattern (same as providers.registry).
var registrations []Registration

// Register adds an adapter registration to the global registry.
// It is invoked by providers.Register() for each entry returned by
// Provider.TypedRegistrations() — provider code must not call it directly
// (ARCHITECTURE.md § Rules, "Register each provider atomically through providers.Register()").
func Register(reg Registration) {
	resources.RegisterGroupAliases(reg.Descriptor.GroupVersionKind(), reg.GroupAliases)
	registrations = append(registrations, reg)
}

// AllRegistrations returns all registered adapter registrations.
func AllRegistrations() []Registration {
	return registrations
}

// RegisterAll registers all globally-registered adapter factories into the
// given discovery registry. This should be called after creating a Registry
// in resource command setup.
func RegisterAll(ctx context.Context, reg RegistryAccess) {
	logger := logging.FromContext(ctx)
	for _, r := range registrations {
		logger.Debug("registering provider adapter",
			"gvk", r.GVK.String(),
			"aliases", r.Aliases,
		)
		reg.RegisterAdapter(r.Factory, r.Descriptor, r.Aliases)
	}
}

// SchemaForGVK returns the registered schema for the given GVK, or nil.
func SchemaForGVK(gvk schema.GroupVersionKind) json.RawMessage {
	for _, r := range registrations {
		if r.GVK == gvk && r.Schema != nil {
			return r.Schema()
		}
	}
	return nil
}

// ExampleForGVK returns the registered example for the given GVK, or nil.
func ExampleForGVK(gvk schema.GroupVersionKind) json.RawMessage {
	for _, r := range registrations {
		if r.GVK == gvk && r.Example != nil {
			return r.Example
		}
	}
	return nil
}

// CheckMutation applies a registered resource's mutation policy without loading
// configuration or instantiating its adapter. It refuses every mutation of a
// cluster-scoped kind. Other unregistered resources are allowed.
func CheckMutation(desc resources.Descriptor, operation string) error {
	if err := resources.CheckClusterScopedOperation(desc, operation); err != nil {
		return err
	}

	gvk := resources.NormalizeGVK(desc.GroupVersionKind())
	for _, reg := range registrations {
		if reg.GVK == gvk && reg.CheckMutation != nil {
			return reg.CheckMutation(operation)
		}
	}
	return nil
}

// RetainsLocalDuplicates reports whether local batch operations must preserve
// every envelope for this registered kind rather than deduplicating by name.
func RetainsLocalDuplicates(gvk schema.GroupVersionKind) bool {
	gvk = resources.NormalizeGVK(gvk)
	for _, reg := range registrations {
		if reg.GVK == gvk {
			return reg.RetainLocalDuplicates
		}
	}
	return false
}
