package kg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/gcx/cmd/gcx/fail"
	"github.com/grafana/gcx/internal/auth"
	"github.com/grafana/gcx/internal/config"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/providers/native"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/resources/remote"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

// fakeKGAtlas serves the kgatlas kinds from memory, keyed by plural.
type fakeKGAtlas struct {
	native.Client

	objects map[string]map[string]*unstructured.Unstructured
	listErr map[string]error
	writes  []string
}

func (f *fakeKGAtlas) List(_ context.Context, desc resources.Descriptor, _ metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if err := f.listErr[desc.Plural]; err != nil {
		return nil, err
	}
	list := &unstructured.UnstructuredList{}
	for _, obj := range f.objects[desc.Plural] {
		list.Items = append(list.Items, *obj.DeepCopy())
	}
	return list, nil
}

func (f *fakeKGAtlas) Get(_ context.Context, desc resources.Descriptor, name string, _ metav1.GetOptions) (*unstructured.Unstructured, error) {
	if obj, ok := f.objects[desc.Plural][name]; ok {
		return obj.DeepCopy(), nil
	}
	return nil, apierrors.NewNotFound(schema.GroupResource{Group: derivationsGroup, Resource: desc.Plural}, name)
}

func (f *fakeKGAtlas) Create(_ context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions) (*unstructured.Unstructured, error) {
	if len(opts.DryRun) > 0 {
		f.writes = append(f.writes, "dry-run create "+obj.GetName())
		return obj, nil
	}
	f.writes = append(f.writes, "create "+obj.GetNamespace()+"/"+obj.GetName())
	f.put(desc.Plural, obj)
	return obj, nil
}

func (f *fakeKGAtlas) Update(_ context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	if len(opts.DryRun) > 0 {
		f.writes = append(f.writes, "dry-run update "+obj.GetName())
		return obj, nil
	}
	f.writes = append(f.writes, "update "+obj.GetNamespace()+"/"+obj.GetName())
	f.put(desc.Plural, obj)
	return obj, nil
}

func (f *fakeKGAtlas) Delete(_ context.Context, desc resources.Descriptor, name string, _ metav1.DeleteOptions) error {
	if _, ok := f.objects[desc.Plural][name]; !ok {
		return apierrors.NewNotFound(schema.GroupResource{Group: derivationsGroup, Resource: desc.Plural}, name)
	}
	f.writes = append(f.writes, "delete "+name)
	delete(f.objects[desc.Plural], name)
	return nil
}

func (f *fakeKGAtlas) put(plural string, obj *unstructured.Unstructured) {
	if f.objects[plural] == nil {
		f.objects[plural] = map[string]*unstructured.Unstructured{}
	}
	f.objects[plural][obj.GetName()] = obj.DeepCopy()
}

type fakeRegistry struct{ descs resources.Descriptors }

func (r fakeRegistry) SupportedResources() resources.Descriptors { return r.descs }

func kgAtlasDescriptor(plural, kind string) resources.Descriptor {
	return resources.Descriptor{GroupVersion: schema.GroupVersion{Group: derivationsGroup, Version: "v1alpha1"}, Kind: kind, Plural: plural, Singular: strings.TrimSuffix(plural, "s")}
}

func newFakeKGAtlas() *fakeKGAtlas {
	f := &fakeKGAtlas{objects: map[string]map[string]*unstructured.Unstructured{}, listErr: map[string]error{}}
	shared, tenant := testStackSchemas()
	for i := range shared {
		f.put(sharedSchemasResource, &shared[i])
	}
	for i := range tenant {
		f.put(tenantSchemasResource, &tenant[i])
	}
	return f
}

// guardedKGAtlas stands in for the shared dry-run guard: a dry-run write to
// a resource the guard config does not list as honoring server-side dry run
// sends nothing and returns adapter.ErrDryRunUnverified.
type guardedKGAtlas struct {
	*fakeKGAtlas

	serverDryRun bool
}

func (g guardedKGAtlas) Create(ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.CreateOptions) (*unstructured.Unstructured, error) {
	if len(opts.DryRun) > 0 && !g.serverDryRun {
		return nil, adapter.ErrDryRunUnverified
	}
	return g.fakeKGAtlas.Create(ctx, desc, obj, opts)
}

func (g guardedKGAtlas) Update(ctx context.Context, desc resources.Descriptor, obj *unstructured.Unstructured, opts metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	if len(opts.DryRun) > 0 && !g.serverDryRun {
		return nil, adapter.ErrDryRunUnverified
	}
	return g.fakeKGAtlas.Update(ctx, desc, obj, opts)
}

func newTestDerivationsCommand(f *fakeKGAtlas, assumeServerDryRun ...string) *cobra.Command {
	cfg := config.NamespacedRESTConfig{Namespace: "stacks-12345"}
	bind := func(plural, kind string) native.Binding {
		return native.Fixed(native.Access{Client: f, Descriptor: kgAtlasDescriptor(plural, kind), Config: cfg})
	}
	derivations := kgAtlasDescriptor(derivationsResource, derivationKind)
	return newDerivationsCommandWithDeps(derivationDeps{
		derivations:   bind(derivationsResource, derivationKind),
		tenantSchemas: bind(tenantSchemasResource, "KgSchema"),
		sharedSchemas: bind(sharedSchemasResource, "SystemKgSchema"),
		newPusher: func(_ context.Context, _ config.NamespacedRESTConfig, guard remote.GuardConfig) (*remote.Pusher, error) {
			client := guardedKGAtlas{fakeKGAtlas: f, serverDryRun: slices.Contains(guard.AssumeServerDryRun, derivationsResource+"."+derivationsGroup)}
			return remote.NewPusher(client, fakeRegistry{descs: resources.Descriptors{derivations}}), nil
		},
		assumeServerDryRun: func(context.Context) []string { return assumeServerDryRun },
	})
}

func runDerivations(t *testing.T, cmd *cobra.Command, stdin string, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), errOut.String(), err
}

func writeDerivationFile(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	data, err := yaml.Marshal(obj.Object)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "derivation.yaml")
	require.NoError(t, os.WriteFile(path, data, 0o600))
	return path
}

func TestDerivationsPushCreatesThenUpdates(t *testing.T) {
	f := newFakeKGAtlas()
	path := writeDerivationFile(t, testDerivation(nil))

	out, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path, "-o", "json")
	require.NoError(t, err)
	var result DerivationPushResult
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "created", result.Action)
	assert.Nil(t, result.Changed, "the pusher can't tell an update from a no-op")
	assert.Equal(t, "checkout-component-service", result.Target.Name)
	assert.Equal(t, "stacks-12345", result.Target.Namespace)
	assert.True(t, result.Validated)
	assert.Empty(t, result.Warnings)
	assert.Equal(t, []string{"create stacks-12345/checkout-component-service"}, f.writes)

	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
	require.NoError(t, err)
	assert.Contains(t, out, `Derivation "checkout-component-service" updated`)
	assert.Equal(t, "update stacks-12345/checkout-component-service", f.writes[1])
}

func TestDerivationsPushRefusesUnloadedImport(t *testing.T) {
	f := newFakeKGAtlas()
	obj := testDerivation(func(s map[string]any) {
		specItem(s, "imports", 1)["version"] = "v2"
		s["to"] = "infra.Service"
	})
	path := writeDerivationFile(t, obj)

	_, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, `derivation "checkout-component-service" failed 1 check(s); nothing was pushed`)
	assert.Contains(t, detailed.Details, `spec.to "infra.Service": prefix "infra" is not the local name of any import`)
	assert.Empty(t, f.writes)

	// The local check passes once the prefix is fixed; the stack check names the import.
	obj = testDerivation(func(s map[string]any) { specItem(s, "imports", 1)["version"] = "v2" })
	path = writeDerivationFile(t, obj)
	_, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Details, `spec.imports[1] "metrics/v2": schema version is not loaded; this stack has SystemKgSchema metrics at v1`)
	assert.Empty(t, f.writes)

	// --skip-validation publishes anyway.
	_, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path, "--skip-validation")
	require.NoError(t, err)
	assert.Len(t, f.writes, 1)
}

func TestDerivationsPushWarnsAndPublishes(t *testing.T) {
	f := newFakeKGAtlas()
	obj := testDerivation(func(s map[string]any) {
		specItem(s, "match", 0)["fromProperty"] = "service_name"
	})
	out, errOut, err := runDerivations(t, newTestDerivationsCommand(f), mustYAML(t, obj), "push", "-f", "-", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, errOut, `spec.match[0].fromProperty "service_name"`)
	var result DerivationPushResult
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	require.Len(t, result.Warnings, 1)
	assert.Equal(t, "spec.match[0].fromProperty", result.Warnings[0].Field)
	assert.Len(t, f.writes, 1)
}

func TestDerivationsPushSkipValidationStillRequiresDerivationKind(t *testing.T) {
	f := newFakeKGAtlas()
	shared, _ := testStackSchemas()
	schema := shared[0].DeepCopy()
	schema.SetKind("KgSchema")

	_, _, err := runDerivations(t, newTestDerivationsCommand(f), mustYAML(t, schema), "push", "-f", "-", "--skip-validation")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Details, `kind "KgSchema": must be KgRelationDerivation`)
	assert.Empty(t, f.writes)
}

func TestDerivationsPushSchemaReadFailure(t *testing.T) {
	f := newFakeKGAtlas()
	f.listErr[sharedSchemasResource] = errors.New("connection reset")
	path := writeDerivationFile(t, testDerivation(nil))

	_, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, "could not read the stack's Knowledge Graph schemas")
	assert.Contains(t, strings.Join(detailed.Suggestions, "\n"), "--skip-validation")
	assert.Nil(t, detailed.ExitCode)
	assert.Empty(t, f.writes)
}

func TestDerivationsPushSchemaReadAuthFailureKeepsExitCode(t *testing.T) {
	for name, readErr := range map[string]error{
		"unauthorized":          apierrors.NewUnauthorized("token expired"),
		"forbidden":             apierrors.NewForbidden(schema.GroupResource{Group: derivationsGroup, Resource: tenantSchemasResource}, "", errors.New("no access")),
		"refresh token expired": fmt.Errorf("list: %w", auth.ErrRefreshTokenExpired),
		"refresh token missing": fmt.Errorf("list: %w", auth.ErrRefreshTokenMissing),
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeKGAtlas()
			f.listErr[tenantSchemasResource] = readErr
			path := writeDerivationFile(t, testDerivation(nil))

			_, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
			require.Error(t, err)
			// The shared converter, not this command, classifies auth failures.
			detailed := fail.ErrorToDetailedError(err)
			require.NotNil(t, detailed.ExitCode)
			assert.Equal(t, gcxerrors.ExitAuthFailure, *detailed.ExitCode)
			assert.Empty(t, f.writes)
		})
	}
}

func TestDerivationsPushDryRunWritesNothing(t *testing.T) {
	f := newFakeKGAtlas()
	path := writeDerivationFile(t, testDerivation(nil))

	// By default the guard sends nothing, so only gcx's checks ran.
	out, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path, "--dry-run", "-o", "json")
	require.NoError(t, err)
	var result DerivationPushResult
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, actionChecked, result.Action)
	assert.True(t, result.DryRun)
	assert.True(t, result.Validated)
	assert.Equal(t, "not server-verified", result.SkipReason)
	assert.Empty(t, f.writes)

	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path, "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, out, `Derivation "checkout-component-service" passed gcx's checks (dry run, nothing sent; the server did not check it)`)
	assert.NotContains(t, out, "not pushed")

	// With --skip-validation only the kind was checked, and the text says so.
	unknown := writeDerivationFile(t, testDerivation(func(s map[string]any) { specItem(s, "imports", 1)["domain"] = "nosuch" }))
	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", unknown, "--dry-run", "--skip-validation")
	require.NoError(t, err)
	assert.NotContains(t, out, "passed gcx's checks")
	assert.Contains(t, out, "its references were not checked (--skip-validation)")

	// When the context asserts kgatlas honors server-side dry run, the server
	// checks it too.
	out, _, err = runDerivations(t, newTestDerivationsCommand(f, derivationsResource+"."+derivationsGroup), "", "push", "-f", path, "--dry-run", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out), &result))
	assert.Equal(t, "pushed", result.Action) // a dry run records no receipt
	assert.True(t, result.DryRun)
	assert.Equal(t, []string{"dry-run create checkout-component-service"}, f.writes)
	assert.Empty(t, f.objects[derivationsResource])
}

func TestDerivationsListGetDelete(t *testing.T) {
	f := newFakeKGAtlas()
	f.put(derivationsResource, testDerivation(nil))

	out, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "checkout-component-service")
	assert.Contains(t, out, "checkout.Component")
	assert.Contains(t, out, "serviceName=name,env=env")

	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "list", "-o", "wide")
	require.NoError(t, err)
	assert.Contains(t, out, "tenant/checkout/v1,metrics/v1")

	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "get", "checkout-component-service")
	require.NoError(t, err)
	assert.Contains(t, out, "relationshipType: metrics.IMPLEMENTED_BY")

	_, _, err = runDerivations(t, newTestDerivationsCommand(f), "n\n", "delete", "checkout-component-service")
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	require.NotNil(t, detailed.ExitCode)
	assert.Equal(t, gcxerrors.ExitCancelled, *detailed.ExitCode)
	assert.Empty(t, f.writes)

	out, _, err = runDerivations(t, newTestDerivationsCommand(f), "", "delete", "checkout-component-service", "--force", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, out, `"action": "deleted"`)
	assert.Equal(t, []string{"delete checkout-component-service"}, f.writes)
}

func TestDerivationsListShowsMatchIfBothMissing(t *testing.T) {
	f := newFakeKGAtlas()
	f.put(derivationsResource, testDerivation(func(s map[string]any) {
		specItem(s, "match", 1)["matchIfBothMissing"] = false
		specAppend(s, "match", map[string]any{"fromProperty": "cluster", "toProperty": "cluster", "matchIfBothMissing": true})
	}))

	out, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "list")
	require.NoError(t, err)
	// A pair without the field keeps the from=to form.
	assert.Contains(t, out, "serviceName=name,env=env(bothMissing:false),cluster=cluster(bothMissing:true)")
}

func TestDerivationsPushRefusesNoStrictPair(t *testing.T) {
	f := newFakeKGAtlas()
	obj := testDerivation(func(s map[string]any) { specItem(s, "match", 0)["matchIfBothMissing"] = true })
	path := writeDerivationFile(t, obj)

	_, _, err := runDerivations(t, newTestDerivationsCommand(f), "", "push", "-f", path)
	var detailed *gcxerrors.DetailedError
	require.ErrorAs(t, err, &detailed)
	assert.Contains(t, detailed.Summary, `derivation "checkout-component-service" failed 1 check(s); nothing was pushed`)
	assert.Contains(t, detailed.Details, `spec.match[0].matchIfBothMissing "serviceName=name": is true on a pair that is not a scope-key pair, and no pair is strict`)
	assert.Empty(t, f.writes)
}

func mustYAML(t *testing.T, obj *unstructured.Unstructured) string {
	t.Helper()
	data, err := yaml.Marshal(obj.Object)
	require.NoError(t, err)
	return string(data)
}
