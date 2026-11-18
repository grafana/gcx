package alert

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/prometheus/common/model"
	"github.com/spf13/pflag"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type ruleImportNotificationSettings struct {
	Receiver            string   `json:"receiver,omitempty"`
	Policy              string   `json:"policy,omitempty"`
	GroupBy             []string `json:"group_by,omitempty"`
	GroupWait           string   `json:"group_wait,omitempty"`
	GroupInterval       string   `json:"group_interval,omitempty"`
	RepeatInterval      string   `json:"repeat_interval,omitempty"`
	MuteTimeIntervals   []string `json:"mute_time_intervals,omitempty"`
	ActiveTimeIntervals []string `json:"active_time_intervals,omitempty"`
}

type ruleImportNotifications struct {
	settings ruleImportNotificationSettings
}

func (n *ruleImportNotifications) setup(flags *pflag.FlagSet) {
	flags.StringVar(&n.settings.Receiver, "contact-point", "", "Send notifications to this contact point by name")
	flags.StringVar(&n.settings.Policy, "routing-tree", "", "Send notifications through this named routing tree")
	flags.StringArrayVar(&n.settings.GroupBy, "group-by", nil, "Group notifications by this label (repeatable, requires --contact-point)")
	flags.StringVar(&n.settings.GroupWait, "group-wait", "", "Initial wait before notifying a group (requires --contact-point)")
	flags.StringVar(&n.settings.GroupInterval, "group-interval", "", "Wait before notifying again about changes to a group (requires --contact-point)")
	flags.StringVar(&n.settings.RepeatInterval, "repeat-interval", "", "Wait before repeating a notification (requires --contact-point)")
	flags.StringArrayVar(&n.settings.MuteTimeIntervals, "mute-time-interval", nil, "Mute notifications during this named interval (repeatable, requires --contact-point)")
	flags.StringArrayVar(&n.settings.ActiveTimeIntervals, "active-time-interval", nil, "Send notifications only during this named interval (repeatable, requires --contact-point)")
}

func (n *ruleImportNotifications) configured() bool {
	return n.settings.Receiver != "" || n.settings.Policy != ""
}

func (n *ruleImportNotifications) validate(flags *pflag.FlagSet) error {
	contact := flags.Changed("contact-point")
	if contact && flags.Changed("routing-tree") {
		return errors.New("--contact-point and --routing-tree are mutually exclusive")
	}
	for _, option := range []struct {
		flag     string
		names    []string
		override bool
	}{
		{"contact-point", []string{n.settings.Receiver}, false},
		{"routing-tree", []string{n.settings.Policy}, false},
		{"group-by", n.settings.GroupBy, true},
		{"mute-time-interval", n.settings.MuteTimeIntervals, true},
		{"active-time-interval", n.settings.ActiveTimeIntervals, true},
	} {
		if !flags.Changed(option.flag) {
			continue
		}
		if option.override && !contact {
			return fmt.Errorf("--%s requires --contact-point", option.flag)
		}
		for _, name := range option.names {
			if err := validateRuleImportName("--"+option.flag, name); err != nil {
				return err
			}
		}
	}
	if isDefaultRoutingTree(n.settings.Policy) {
		return errors.New("--routing-tree must name a non-default routing tree")
	}
	// Match Grafana's ContactPointRouting.Validate. It does not normalize labels
	// here or compare durations to each other.
	for _, option := range []struct {
		flag  string
		value *string
	}{
		{"group-wait", &n.settings.GroupWait},
		{"group-interval", &n.settings.GroupInterval},
		{"repeat-interval", &n.settings.RepeatInterval},
	} {
		if !flags.Changed(option.flag) {
			continue
		}
		if !contact {
			return fmt.Errorf("--%s requires --contact-point", option.flag)
		}
		*option.value = strings.TrimSpace(*option.value)
		duration, err := model.ParseDuration(*option.value)
		if err != nil {
			return fmt.Errorf("invalid --%s: %w", option.flag, err)
		}
		if duration == 0 && option.flag != "group-wait" {
			return fmt.Errorf("--%s must be greater than zero", option.flag)
		}
	}
	seen := make(map[string]bool, len(n.settings.GroupBy))
	for _, label := range n.settings.GroupBy {
		if seen[label] {
			return fmt.Errorf("duplicate --group-by label %q", label)
		}
		seen[label] = true
	}
	seenIntervals := make(map[string]bool)
	for _, name := range slices.Concat(n.settings.MuteTimeIntervals, n.settings.ActiveTimeIntervals) {
		if seenIntervals[name] {
			return fmt.Errorf("duplicate time interval %q in --mute-time-interval or --active-time-interval", name)
		}
		seenIntervals[name] = true
	}
	return nil
}

func (n *ruleImportNotifications) checkReferences(ctx context.Context, loader GrafanaConfigLoader) error {
	if n.settings.Policy != "" {
		access, err := routingTreesBinding(loader).Load(ctx, native.LoadOptions{})
		if err != nil {
			return err
		}
		// The native GET exposes staged imports only with alertingImportAlertmanagerAPI,
		// but validation also accepts a stored import identifier with the toggle off.
		// See Grafana's notifier/routes/service.go:120-129 vs notifier/validation.go:101-103.
		_, err = access.Client.Get(ctx, access.Descriptor, n.settings.Policy, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("routing tree %q not found", n.settings.Policy)
		}
		return err
	}
	if n.settings.Receiver == "" {
		return nil
	}
	if err := n.checkReceiver(ctx, loader); err != nil {
		return err
	}
	intervals := slices.Concat(n.settings.MuteTimeIntervals, n.settings.ActiveTimeIntervals)
	if len(intervals) == 0 {
		return nil
	}
	access, err := timeIntervalsBinding(loader).Load(ctx, native.LoadOptions{})
	if err != nil {
		return err
	}
	list, err := access.Client.List(ctx, access.Descriptor, metav1.ListOptions{})
	if err != nil {
		return err
	}
	for _, name := range intervals {
		if err := checkUsableNotificationName(list.Items, "name", "time interval", name); err != nil {
			return err
		}
	}
	return nil
}

func (n *ruleImportNotifications) checkReceiver(ctx context.Context, loader GrafanaConfigLoader) error {
	resource := schema.GroupResource{Group: routingTreesGroup, Resource: "receivers"}
	binding := native.Bind(loader, native.Config{Group: resource.Group, Resource: resource.Resource},
		native.WithRegistry(func(ctx context.Context, cfg config.NamespacedRESTConfig) (*discovery.Registry, error) {
			return discovery.NewRegistryWithPrivateResource(ctx, cfg, resource)
		}))
	access, err := binding.Load(ctx, native.LoadOptions{})
	if err != nil {
		return err
	}
	selector := fields.OneTermEqualSelector("spec.title", n.settings.Receiver)
	list, err := access.Client.List(ctx, access.Descriptor, metav1.ListOptions{FieldSelector: selector.String()})
	if err != nil {
		return err
	}
	return checkUsableNotificationName(list.Items, "title", "contact point", n.settings.Receiver)
}

func checkUsableNotificationName(items []unstructured.Unstructured, field, kind, name string) error {
	staged := false
	for _, item := range items {
		title, _, _ := unstructured.NestedString(item.Object, "spec", field)
		if title != name {
			continue
		}
		switch item.GetAnnotations()["grafana.com/canUse"] {
		case "true":
			return nil
		case "false":
			staged = true
		}
	}
	if staged {
		return fmt.Errorf("%s %q belongs to a staged Alertmanager import and cannot be used by rules; promote the import first", kind, name)
	}
	return fmt.Errorf("%s %q not found", kind, name)
}
