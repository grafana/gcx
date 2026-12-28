package dashboards

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/grafana-app-sdk/logging"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// lifecycleSettingName is the name of the one org-scoped dashboard lifecycle
// setting object Grafana reads.
const lifecycleSettingName = "default"

// lifecycleSettingTimeout bounds the setting read so a slow or unreachable
// API never holds up a command.
const lifecycleSettingTimeout = 5 * time.Second

// lifecycleSettingDescriptor describes Grafana Enterprise's org-scoped
// dashboard lifecycle setting, which holds the org's draft mode switch.
func lifecycleSettingDescriptor() resources.Descriptor {
	return resources.Descriptor{
		GroupVersion: schema.GroupVersion{Group: "dashboardlifecycle.grafana.app", Version: "v0alpha1"},
		Kind:         "LifecycleSetting",
		Singular:     "lifecyclesetting",
		Plural:       "lifecyclesettings",
	}
}

// LifecycleSettingGetter is the read access ReadDraftMode needs.
// *dynamic.NamespacedClient satisfies it.
type LifecycleSettingGetter interface {
	Get(ctx context.Context, desc resources.Descriptor, name string, opts metav1.GetOptions) (*unstructured.Unstructured, error)
}

// DraftMode is the org's dashboard draft mode as gcx could read it.
type DraftMode int

const (
	// DraftModeUnavailable means the setting could not be read. When the
	// error wraps ErrSettingUnavailable the stack has no usable setting: no
	// setting API (OSS, unlicensed: 404), the feature flag off for the org
	// (403), an org that never saved it (404), or a malformed setting. Any
	// other error (auth, network, timeout, 5xx) is returned as is. Grafana
	// hides drafts only when draft mode is on, so the caller cannot tell
	// whether they are hidden.
	DraftModeUnavailable DraftMode = iota
	// DraftModeOff means the setting was read and draft mode is off.
	DraftModeOff
	// DraftModeOn means the setting was read and draft mode is on: Grafana
	// hides drafts and understands the include-drafts selector.
	DraftModeOn
)

// ErrSettingUnavailable marks a read that shows the stack has no usable
// draft mode setting, as opposed to a request that failed.
var ErrSettingUnavailable = errors.New("the draft mode setting is unavailable")

// settingUnavailableError marks err as ErrSettingUnavailable while keeping
// err's own message, so callers print the reason once without a prefix.
type settingUnavailableError struct{ err error }

func (e settingUnavailableError) Error() string   { return e.err.Error() }
func (e settingUnavailableError) Unwrap() []error { return []error{ErrSettingUnavailable, e.err} }

// SettingUnavailable marks err as a read that shows the stack has no usable
// draft mode setting. errors.Is(result, ErrSettingUnavailable) holds, and
// the message stays err's own.
func SettingUnavailable(err error) error {
	return settingUnavailableError{err: err}
}

// errNoDraftModeField reports a setting without a boolean spec.draftMode.
var errNoDraftModeField = SettingUnavailable(errors.New("the lifecycle setting has no boolean spec.draftMode"))

// ReadDraftMode reads the org's draft mode. For DraftModeUnavailable it also
// returns the reason the setting could not be read, wrapping
// ErrSettingUnavailable when the stack has no usable setting. The setting is
// read fresh on every call: an admin can flip it at any time.
func ReadDraftMode(ctx context.Context, getter LifecycleSettingGetter) (DraftMode, error) {
	ctx, cancel := context.WithTimeout(ctx, lifecycleSettingTimeout)
	defer cancel()

	log := logging.FromContext(ctx)
	setting, err := getter.Get(ctx, lifecycleSettingDescriptor(), lifecycleSettingName, metav1.GetOptions{})
	if err != nil {
		log.Debug("dashboard draft mode setting unavailable", "error", err)
		if settingMissing(err) {
			return DraftModeUnavailable, SettingUnavailable(err)
		}
		return DraftModeUnavailable, err
	}

	enabled, found, err := unstructured.NestedBool(setting.Object, "spec", "draftMode")
	switch {
	case err != nil:
		log.Debug("dashboard draft mode setting has a malformed spec.draftMode", "error", err)
		return DraftModeUnavailable, errNoDraftModeField
	case !found, !enabled:
		return DraftModeOff, nil
	default:
		return DraftModeOn, nil
	}
}

// settingMissing reports whether err is a 403 or 404 from the setting API,
// which means the stack has no usable setting rather than a failed request.
func settingMissing(err error) bool {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return false
	}
	code := status.Status().Code
	return code == http.StatusForbidden || code == http.StatusNotFound
}
