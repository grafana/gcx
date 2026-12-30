package dynamic

import (
	"context"
	"fmt"

	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/shared"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/pager"
)

// defaultMaxConcurrentGetRequests bounds the per-name fan-out in GetMultiple by
// default. Override via WithMaxConcurrentGetRequests.
const defaultMaxConcurrentGetRequests = shared.DefaultMaxConcurrency

// defaultListPageSize bounds each page requested by List when opts.Limit == 0.
// client-go's pager defaults to 500, which works for small Kubernetes objects but
// causes large Grafana resources (such as full dashboard specs) to spike server
// memory and OOM memory-constrained Grafana instances.
const defaultListPageSize int64 = 100

// NamespacedClient is a dynamic client with a namespace and a discovery registry.
// It sends requests for cluster-scoped descriptors without the namespace.
// It does not refuse writes to them: callers run adapter.CheckMutation first.
type NamespacedClient struct {
	namespace                string
	client                   dynamic.Interface
	maxConcurrentGetRequests int
}

// NamespacedClientOption configures a NamespacedClient.
type NamespacedClientOption func(*NamespacedClient)

// WithMaxConcurrentGetRequests overrides the default fan-out cap (10) used by
// GetMultiple to bound concurrent per-name GET requests.
func WithMaxConcurrentGetRequests(n int) NamespacedClientOption {
	return func(c *NamespacedClient) {
		c.maxConcurrentGetRequests = n
	}
}

// NewDefaultNamespacedClient creates a new namespaced dynamic client using the default discovery registry.
func NewDefaultNamespacedClient(cfg config.NamespacedRESTConfig, opts ...NamespacedClientOption) (*NamespacedClient, error) {
	client, err := dynamic.NewForConfig(&cfg.Config)
	if err != nil {
		return nil, err
	}

	return NewNamespacedClient(cfg.Namespace, client, opts...), nil
}

// NewNamespacedClient creates a new namespaced dynamic client.
func NewNamespacedClient(namespace string, client dynamic.Interface, opts ...NamespacedClientOption) *NamespacedClient {
	c := &NamespacedClient{
		client:                   client,
		namespace:                namespace,
		maxConcurrentGetRequests: defaultMaxConcurrentGetRequests,
	}

	for _, opt := range opts {
		opt(c)
	}

	return c
}

// List lists resources from the server.
//
// When opts.Limit > 0, a single direct API call is made and the response
// (including its Continue token) is returned as-is. This enables callers
// to detect truncated results and display pagination hints.
//
// When opts.Limit == 0, the client-go pager fetches all pages transparently
// using defaultListPageSize items per page.
func (c *NamespacedClient) List(
	ctx context.Context, desc resources.Descriptor, opts metav1.ListOptions,
) (*unstructured.UnstructuredList, error) {
	if opts.Limit > 0 {
		res, err := c.resource(desc).List(ctx, opts)
		return res, ParseStatusError(err)
	}

	pager := pager.New(func(ctx context.Context, opts metav1.ListOptions) (runtime.Object, error) {
		return c.resource(desc).List(ctx, opts)
	})
	pager.PageSize = defaultListPageSize

	res := unstructured.UnstructuredList{
		Items: make([]unstructured.Unstructured, 0),
	}
	res.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   desc.GroupVersion.Group,
		Version: desc.GroupVersion.Version,
		Kind:    desc.Kind + "List",
	})

	if err := pager.EachListItemWithAlloc(ctx, opts, func(obj runtime.Object) error {
		item, ok := obj.(*unstructured.Unstructured)
		if !ok {
			return fmt.Errorf("expected *unstructured.Unstructured, got %T", obj)
		}

		res.Items = append(res.Items, *item)

		return nil
	}); err != nil {
		return nil, ParseStatusError(err)
	}

	return &res, nil
}

// GetMultiple gets multiple resources from the server.
//
// Kubernetes does not support getting multiple resources by name,
// so instead we list all resources and filter on the client side.
//
// Ideally we'd like to use field selectors,
// but Kubernetes does not support set-based operators in field selectors (only in labels).
func (c *NamespacedClient) GetMultiple(
	ctx context.Context, desc resources.Descriptor, names []string, opts metav1.GetOptions,
) ([]unstructured.Unstructured, error) {
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(c.maxConcurrentGetRequests)

	res := make([]unstructured.Unstructured, len(names))

	for i, it := range names {
		g.Go(func() error {
			item, err := c.Get(ctx, desc, it, opts)
			if err != nil {
				return err
			}

			// NB: it's important to set via the index,
			// because `append`ing would create a race condition.
			res[i] = *item

			return nil
		})
	}

	if err := g.Wait(); err != nil {
		return nil, err
	}

	return res, nil
}

// Get gets a resource from the server.
func (c *NamespacedClient) Get(
	ctx context.Context, desc resources.Descriptor, name string, opts metav1.GetOptions,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(desc).Get(ctx, name, opts)
	return res, ParseStatusError(err)
}

// Create creates a resource on the server.
func (c *NamespacedClient) Create(
	ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(desc).Create(ctx, obj, opts)
	return res, ParseStatusError(err)
}

// Update updates a resource on the server.
func (c *NamespacedClient) Update(
	ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(desc).Update(ctx, obj, opts)
	return res, ParseStatusError(err)
}

// Delete deletes a resource on the server.
func (c *NamespacedClient) Delete(
	ctx context.Context, desc resources.Descriptor, name string, opts metav1.DeleteOptions,
) error {
	err := c.resource(desc).Delete(ctx, name, opts)
	return ParseStatusError(err)
}

// Apply applies a resource on the server.
func (c *NamespacedClient) Apply(
	ctx context.Context, desc resources.Descriptor, name string, obj *unstructured.Unstructured, opts metav1.ApplyOptions,
) (*unstructured.Unstructured, error) {
	res, err := c.resource(desc).Apply(ctx, name, obj, opts)
	return res, ParseStatusError(err)
}

// resource returns the dynamic resource interface for desc.
// Cluster-scoped kinds are served at /apis/<group>/<version>/<plural>,
// so the namespace is added only for namespaced kinds.
func (c *NamespacedClient) resource(desc resources.Descriptor) dynamic.ResourceInterface {
	res := c.client.Resource(desc.GroupVersionResource())
	if desc.ClusterScoped {
		return res
	}

	return res.Namespace(c.namespace)
}
