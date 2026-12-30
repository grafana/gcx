package remote

import (
	"context"
	"errors"
	"fmt"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/grafanameta"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/resources/discovery"
	"github.com/grafana/gcx/internal/resources/dynamic"
	"github.com/grafana/gcx/internal/shared"
	"github.com/grafana/grafana-app-sdk/logging"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// PushRegistry is a registry of resources that can be pushed to Grafana.
type PushRegistry interface {
	SupportedResources() resources.Descriptors
}

// PushLister is an optional interface that PushClient implementations may satisfy
// to enable listing resources on the target. Used for natural-key matching during
// cross-stack push operations.
type PushLister interface {
	List(ctx context.Context, desc resources.Descriptor, opts metav1.ListOptions) (*unstructured.UnstructuredList, error)
}

// PushClient is a client that can push resources to Grafana.
type PushClient interface {
	Create(
		ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions,
	) (*unstructured.Unstructured, error)

	Update(
		ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions,
	) (*unstructured.Unstructured, error)

	Get(
		ctx context.Context, desc resources.Descriptor, name string, opts metav1.GetOptions,
	) (*unstructured.Unstructured, error)
}

// Pusher takes care of pushing resources to Grafana API.
type Pusher struct {
	client   PushClient
	registry PushRegistry
}

// NewDefaultPusher creates a new Pusher.
// It uses a ResourceClientRouter that delegates to provider adapters for provider-backed
// resource types, and falls back to the default namespaced dynamic client for native resources.
// The dynamic fallback is wrapped in a dry-run guard (configured by opts) so --dry-run never
// silently mutates a resource whose API ignores server-side dryRun.
func NewDefaultPusher(ctx context.Context, cfg config.NamespacedRESTConfig, guard GuardConfig) (*Pusher, error) {
	dynamicClient, err := dynamic.NewDefaultNamespacedClient(cfg)
	if err != nil {
		return nil, err
	}

	guarded := newGuardedRetryDynamicClient(dynamicClient, guard)

	registry, err := discovery.NewDefaultRegistry(ctx, cfg)
	if err != nil {
		return nil, err
	}

	router := buildRouter(guarded, registry)

	return NewPusher(router, registry), nil
}

// NewPusher creates a new Pusher.
func NewPusher(client PushClient, registry PushRegistry) *Pusher {
	return &Pusher{
		client:   client,
		registry: registry,
	}
}

// PushRequest is a request for pushing resources to Grafana.
type PushRequest struct {
	// Include returned identities from successful writes.
	// IncludeSuccesses bounds receipt storage to explicit requests.
	IncludeSuccesses bool

	// A list of resources to push.
	Resources *resources.Resources

	// Processors to apply to resources before pushing them.
	Processors []Processor

	// The maximum number of concurrent pushes.
	MaxConcurrency int

	// Whether the operation should stop upon encountering an error.
	StopOnError bool

	// If set to true, the pusher will use the server-side dry-run feature to simulate the push operations.
	// This will not actually create or update any resources,
	// but will ensure the requests are valid and perform server-side validations.
	DryRun bool

	// Disable log emission for push failures. Callers will have to rely on the OperationSummary
	// returned by the Push() function to explore and report failures.
	NoPushFailureLog bool

	// Populated by Push before any mutation.
	preflight adapter.PushPreflight

	// Whether to include resources managed by other tools.
	IncludeManaged bool
}

// Push pushes resources to Grafana.
// It pushes folders first (respecting parent-child hierarchy), then other resources.
// This ensures that parent folders are created before their children,
// and all folders are created before other resources that depend on them.
func (p *Pusher) Push(ctx context.Context, request PushRequest) (*OperationSummary, error) {
	summary := &OperationSummary{}
	supported := p.supportedDescriptors()

	if request.MaxConcurrency < 1 {
		request.MaxConcurrency = shared.DefaultMaxConcurrency
	}
	var err error
	request.preflight, err = p.newPushPreflight(ctx, request, supported)
	if err != nil {
		return summary, err
	}

	// Create natural key cache for cross-stack matching.
	var lister PushLister
	if l, ok := p.client.(PushLister); ok {
		lister = l
	}
	nkCache := newNaturalKeyCache(lister)

	// Phase 1: Push folders in hierarchical order
	if err := p.pushFolders(ctx, request, supported, summary, nkCache); err != nil {
		return summary, err
	}

	// If all resources were folders, we're done
	if summary.SuccessCount()+summary.FailedCount() >= request.Resources.Len() {
		return summary, nil
	}

	// Phase 2: Push all other (non-folder) resources
	if err := request.Resources.ForEachConcurrently(
		ctx, request.MaxConcurrency, func(ctx context.Context, res *resources.Resource) error {
			if res.IsFolder() {
				return nil
			}

			return p.pushSingleResource(ctx, res, supported, summary, request, nkCache)
		},
	); err != nil {
		return summary, err
	}

	return summary, nil
}

// pushFolders pushes folder resources in hierarchical order (parent before child).
// Folders are grouped by dependency level and pushed level-by-level.
// All folders at the same level can be pushed concurrently.
func (p *Pusher) pushFolders(
	ctx context.Context,
	request PushRequest,
	supported map[schema.GroupVersionKind]resources.Descriptor,
	summary *OperationSummary,
	nkCache *naturalKeyCache,
) error {
	// Collect all folder resources
	var folders []*resources.Resource
	_ = request.Resources.ForEach(func(res *resources.Resource) error {
		if res.IsFolder() {
			folders = append(folders, res)
		}
		return nil
	})

	// Sort folders by dependency levels (parent folders before children)
	folderLevels, err := SortFoldersByDependency(folders)
	if err != nil {
		return err
	}

	// Push folders level by level
	// All folders at the same level can be pushed concurrently
	for _, levelFolders := range folderLevels {
		levelResources := resources.NewResources(levelFolders...)
		if err := levelResources.ForEachConcurrently(
			ctx, request.MaxConcurrency, func(ctx context.Context, res *resources.Resource) error {
				return p.pushSingleResource(ctx, res, supported, summary, request, nkCache)
			},
		); err != nil {
			return err
		}
	}

	return nil
}

// pushSingleResource pushes a single resource and handles common error scenarios.
func (p *Pusher) pushSingleResource(
	ctx context.Context,
	res *resources.Resource,
	supported map[schema.GroupVersionKind]resources.Descriptor,
	summary *OperationSummary,
	request PushRequest,
	nkCache *naturalKeyCache,
) error {
	name := res.Name()
	// Collapse alternate API groups onto their canonical, statically-registered
	// GVK so a manifest (or fetched object) carrying a per-plugin group — e.g.
	// prometheus.datasource.grafana.app/v0alpha1 — routes to the right adapter.
	// A no-op when no normalizer matches.
	gvk := resources.NormalizeGVK(res.GroupVersionKind())

	logger := logging.FromContext(ctx).With(
		"gvk", gvk,
		"name", name,
		"dryRun", request.DryRun,
	)

	desc, ok := supported[gvk]
	if !ok {
		err := fmt.Errorf("resource not supported by the API: %s/%s", gvk, name)
		summary.RecordFailure(res, err)

		if request.StopOnError {
			return err
		}

		if !request.NoPushFailureLog {
			logger.Warn("Skipping resource not supported by the API")
		}
		return nil
	}

	for _, processor := range request.Processors {
		if err := processor.Process(res); err != nil {
			summary.RecordFailure(res, err)

			if request.StopOnError {
				return err
			}

			if !request.NoPushFailureLog {
				logger.Warn("Failed to process resource", logs.Err(err))
			}

			return nil
		}
	}

	if resources.IsReadOnlyNative(&res.Object) {
		summary.RecordSkipped("read-only")
		logger.Info(resources.ReadOnlyNativeError(&res.Object).Error())
		return nil
	}

	if !res.IsManaged() && !request.IncludeManaged {
		logger.Info(fmt.Sprintf("Skipping resource managed by %s", res.GetManagerKind()))
		return nil
	}

	if err := adapter.CheckMutation(desc, "push"); err != nil {
		summary.RecordFailure(res, err)
		if request.StopOnError {
			return err
		}
		if !request.NoPushFailureLog {
			logger.Warn("Failed to push resource", logs.Err(err))
		}
		return nil
	}

	if err := checkPushPreflight(ctx, request.preflight, res); err != nil {
		summary.RecordFailure(res, err)
		if request.StopOnError {
			return err
		}
		if !request.NoPushFailureLog {
			logger.Warn("Failed push identity preflight", logs.Err(err))
		}
		return nil
	}

	applied, action, target, err := p.upsertResource(ctx, desc, name, res, request.DryRun, logger, nkCache)
	if err != nil {
		var warnings adapter.OperationWarnings
		if errors.As(err, &warnings) {
			summary.RecordWarnings(warnings.OperationWarnings())
		}
		// The guard blocked a dry-run against an API that ignores server-side dryRun.
		// Record it as skipped (not a failure) and keep going, like the puller does for
		// unlistable types.
		if errors.Is(err, errDryRunUnverified) {
			summary.RecordSkipped("not server-verified")
			recordPlanned(summary, request, desc, name, res, action, target)
			logger.Info("Dry-run: change not verified (server-side dry-run unsupported); no changes sent")
			return nil
		}

		summary.RecordFailure(res, err)

		if request.StopOnError {
			return err
		}

		if !request.NoPushFailureLog {
			logger.Warn("Failed to push resource", "source", res.SourcePath(), logs.Err(err))
		}
		return nil
	}

	logger.Info("Resource pushed")
	summary.RecordSuccess()
	if applied != nil && applied.GetName() != "" {
		target = applied.GetName()
	}
	recordPlanned(summary, request, desc, name, res, action, target)
	if request.IncludeSuccesses && !request.DryRun && applied != nil && applied.GetName() != "" {
		summary.RecordApplied(OperationSuccess{RequestedName: name, SourcePath: res.SourcePath(), Action: action, Kind: desc.Kind, Name: applied.GetName(), UID: string(applied.GetUID()), Namespace: applied.GetNamespace()})
	}
	return nil
}

// recordPlanned notes what a dry-run push would do with res. It records nothing
// for a real push, or when the push path did not report an action.
func recordPlanned(summary *OperationSummary, request PushRequest, desc resources.Descriptor, name string, res *resources.Resource, action, target string) {
	if !request.DryRun || action == "" {
		return
	}
	summary.RecordPlanned(OperationSuccess{RequestedName: name, SourcePath: res.SourcePath(), Action: action, Kind: desc.Kind, Name: target})
}

func (p *Pusher) upsertResource(
	ctx context.Context, desc resources.Descriptor, name string, src *resources.Resource, dryRun bool, log logging.Logger, nkCache *naturalKeyCache,
) (*unstructured.Unstructured, string, string, error) {
	var dryRunOpts []string
	if dryRun {
		dryRunOpts = []string{"All"}
	}
	if client, ok := p.client.(interface {
		PushEnvelope(ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions) (bool, error)
	}); ok {
		obj := src.ToUnstructured()
		if handled, err := client.PushEnvelope(ctx, desc, &obj, metav1.CreateOptions{DryRun: dryRunOpts}); handled {
			return nil, "", "", err
		}
	}

	sourceObj := src.ToUnstructured()
	obj := *sourceObj.DeepCopy()
	nativePolicy := resources.HasServerDerivedName(desc.GroupVersionKind())
	var desiredIdentity string
	if nativePolicy {
		var identityErr error
		desiredIdentity, _, identityErr = resources.NativeIdentity(&obj)
		if identityErr != nil {
			return nil, "", "", identityErr
		}
	}

	// An unnamed manifest requests creation (or natural-key matching). Never
	// issue GET with an empty ID: REST APIs may treat it as a collection read.
	var existing *unstructured.Unstructured
	var err error = apierrors.NewNotFound(desc.GroupVersionResource().GroupResource(), name)
	if name != "" {
		existing, err = p.client.Get(ctx, desc, name, metav1.GetOptions{})
	}
	if err == nil && nativePolicy {
		existingIdentity, _, identityErr := resources.NativeIdentity(existing)
		if identityErr != nil || existingIdentity != desiredIdentity {
			err = apierrors.NewNotFound(desc.GroupVersionResource().GroupResource(), name)
		}
	}
	if err == nil {
		if nativePolicy && resources.IsReadOnlyNative(existing) {
			return nil, "", "", fmt.Errorf("cannot update the destination resource: %w; choose a different title for the local resource", resources.ReadOnlyNativeError(existing))
		}
		// Use the destination address and version on updates.
		obj.SetName(existing.GetName())
		obj.SetResourceVersion(existing.GetResourceVersion())
		preserveManagerIdentity(&obj, existing)

		applied, err := p.client.Update(ctx, desc, &obj, metav1.UpdateOptions{
			DryRun: dryRunOpts,
		})
		if err != nil {
			return nil, "updated", obj.GetName(), err
		}

		log.Info("Resource updated")
		return applied, "updated", obj.GetName(), nil
	}

	// If the error is not a NotFound, it's an unexpected API error — surface it.
	if !apierrors.IsNotFound(err) {
		return nil, "", "", err
	}

	// Resource does not exist — try natural key matching for cross-stack push.
	// The metadata.name may be a server-generated ID from a different stack.
	// Look for a resource with the same content identity.
	matched, found, nkErr := findByNaturalKey(ctx, nkCache, desc, &obj, desiredIdentity)
	if nkErr != nil {
		return nil, "", "", nkErr
	}
	if found {
		if nativePolicy && resources.IsReadOnlyNative(matched) {
			return nil, "", "", fmt.Errorf("cannot update the destination resource: %w; choose a different title for the local resource", resources.ReadOnlyNativeError(matched))
		}
		remoteName := matched.GetName()
		obj.SetName(remoteName)
		obj.SetResourceVersion(matched.GetResourceVersion())
		preserveManagerIdentity(&obj, matched)
		applied, err := p.client.Update(ctx, desc, &obj, metav1.UpdateOptions{
			DryRun: dryRunOpts,
		})
		if err != nil {
			return nil, "updated", remoteName, err
		}
		log.Info("Resource updated via natural key match", "remoteName", remoteName)
		return applied, "updated", remoteName, nil
	}

	// No natural key match — create as new resource.
	if nativePolicy {
		obj = *resources.PrepareNativeCreate(&obj)
	}
	grafanameta.GrantCreatorPermissions(&obj)
	applied, err := p.client.Create(ctx, desc, &obj, metav1.CreateOptions{
		DryRun: dryRunOpts,
	})
	if err != nil {
		return nil, "created", "", err
	}

	log.Info("Resource created")
	created := ""
	if applied != nil {
		created = applied.GetName()
	}
	return applied, "created", created, nil
}

// preserveManagerIdentity keeps the live kubectl identity on updates. Grafana
// rejects an update that changes it. Missing manager fields and other manager
// kinds keep the outgoing annotations unchanged.
func preserveManagerIdentity(outgoing, existing *unstructured.Unstructured) {
	outgoingAnnotations := outgoing.GetAnnotations()
	liveAnnotations := existing.GetAnnotations()
	if outgoingAnnotations[grafanameta.AnnoKeyManagerKind] != string(resources.ResourceManagerKind) ||
		outgoingAnnotations[grafanameta.AnnoKeyManagerIdentity] == "" ||
		liveAnnotations[grafanameta.AnnoKeyManagerKind] != string(resources.ResourceManagerKind) ||
		liveAnnotations[grafanameta.AnnoKeyManagerIdentity] == "" {
		return
	}

	outgoingAnnotations[grafanameta.AnnoKeyManagerIdentity] = liveAnnotations[grafanameta.AnnoKeyManagerIdentity]
	outgoing.SetAnnotations(outgoingAnnotations)
}

func (p *Pusher) supportedDescriptors() map[schema.GroupVersionKind]resources.Descriptor {
	supported := p.registry.SupportedResources()

	supportedDescriptors := make(map[schema.GroupVersionKind]resources.Descriptor)
	for _, sup := range supported {
		supportedDescriptors[sup.GroupVersionKind()] = sup
	}

	return supportedDescriptors
}

var errReadOnlyNative = errors.New("read-only native resource")

// newPushPreflight prepares every selected envelope before the first mutation.
func (p *Pusher) newPushPreflight(ctx context.Context, request PushRequest, supported map[schema.GroupVersionKind]resources.Descriptor) (adapter.PushPreflight, error) {
	if request.DryRun {
		return func(context.Context, *resources.Resource) error { return nil }, nil
	}
	client, ok := p.client.(interface {
		NewPushPreflight(ctx context.Context, selections []adapter.PushSelection) (adapter.PushPreflight, error)
	})
	if !ok {
		return func(context.Context, *resources.Resource) error { return nil }, nil
	}
	grouped := make(map[schema.GroupVersionKind]*adapter.PushSelection)
	for _, res := range request.Resources.AsList() {
		gvk := resources.NormalizeGVK(res.GroupVersionKind())
		desc, supportedKind := supported[gvk]
		if !supportedKind || (!res.IsManaged() && !request.IncludeManaged) {
			continue
		}
		if adapter.CheckMutation(desc, "push") != nil {
			continue
		}
		if grouped[gvk] == nil {
			grouped[gvk] = &adapter.PushSelection{Descriptor: desc}
		}
		grouped[gvk].Items = append(grouped[gvk].Items, res)
	}
	selections := make([]adapter.PushSelection, 0, len(grouped))
	for _, selection := range grouped {
		selections = append(selections, *selection)
	}
	return client.NewPushPreflight(ctx, selections)
}

func checkPushPreflight(ctx context.Context, check adapter.PushPreflight, res *resources.Resource) error {
	if check == nil {
		return nil
	}
	return check(ctx, res)
}
