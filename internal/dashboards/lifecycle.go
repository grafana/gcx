package dashboards

import (
	"context"
	"time"

	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/grafana-app-sdk/logging"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// LifecycleSettingName is the name of the one org-scoped dashboard lifecycle
// setting object Grafana reads.
const LifecycleSettingName = "default"

// lifecycleSettingTimeout bounds the setting read so a slow or unreachable
// API never holds up a command.
const lifecycleSettingTimeout = 5 * time.Second

// LifecycleSettingDescriptor describes Grafana Enterprise's org-scoped
// dashboard lifecycle setting, which holds the org's draft mode switch.
//
//nolint:gochecknoglobals // immutable descriptor used by the create and list commands.
var LifecycleSettingDescriptor = resources.Descriptor{
	GroupVersion: schema.GroupVersion{Group: "dashboardlifecycle.grafana.app", Version: "v0alpha1"},
	Kind:         "LifecycleSetting",
	Singular:     "lifecyclesetting",
	Plural:       "lifecyclesettings",
}

// LifecycleSettingGetter is the read access DraftModeEnabled needs.
// *dynamic.NamespacedClient satisfies it.
type LifecycleSettingGetter interface {
	Get(ctx context.Context, desc resources.Descriptor, name string, opts metav1.GetOptions) (*unstructured.Unstructured, error)
}

// DraftModeEnabled reports whether the org's draft mode is on: whether
// Grafana hides drafts and understands the include-drafts selector.
//
// Any failure reads as off, the same as in the Grafana UI. That covers stacks
// without the setting API (OSS, unlicensed: 404), orgs with the feature flag
// off (403), an org that never saved the setting (404) and any other error.
// The setting is read fresh on every call: an admin can flip it at any time.
func DraftModeEnabled(ctx context.Context, getter LifecycleSettingGetter) bool {
	ctx, cancel := context.WithTimeout(ctx, lifecycleSettingTimeout)
	defer cancel()

	log := logging.FromContext(ctx)
	setting, err := getter.Get(ctx, LifecycleSettingDescriptor, LifecycleSettingName, metav1.GetOptions{})
	if err != nil {
		log.Debug("dashboard draft mode setting unavailable; treating draft mode as off", "error", err)
		return false
	}

	enabled, found, err := unstructured.NestedBool(setting.Object, "spec", "draftMode")
	if err != nil || !found {
		log.Debug("dashboard draft mode setting has no spec.draftMode; treating draft mode as off", "error", err)
		return false
	}
	return enabled
}
