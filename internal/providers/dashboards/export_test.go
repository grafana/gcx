package dashboards

import (
	"context"
	"io"

	coredashboards "github.com/grafana/gcx/internal/dashboards"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/resources"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Exported aliases for unexported types and functions, available to external
// test packages only (codec_test.go, provider_test.go, crud_test.go).

// FormatAgeForTest exposes the unexported formatAge function for table-driven tests.
//
//nolint:gochecknoglobals // test-only export; required to expose unexported function to dashboards_test package.
var FormatAgeForTest = formatAge

// NewDashboardTableCodecForTest constructs the dashboard list codec for testing.
func NewDashboardTableCodecForTest(wide bool, grafanaURL string) format.Codec { //nolint:ireturn // tests exercise the registered codec interface.
	name := "table"
	if wide {
		name = "wide"
	}
	return dashboardListTable(grafanaURL).Codec(name)
}

// DecodeManifestForTest exposes the unexported decodeManifest function for table-driven tests.
//
//nolint:gochecknoglobals // test-only export; required to expose unexported function to dashboards_test package.
var DecodeManifestForTest = decodeManifest

// ReadManifestForTest exposes the unexported readManifest function for table-driven tests.
//
//nolint:gochecknoglobals // test-only export; required to expose unexported function to dashboards_test package.
var ReadManifestForTest = readManifest

// WrapUpdateErrorForTest exposes the unexported wrapUpdateError function for
// table-driven tests.
//
//nolint:gochecknoglobals // test-only export; required to expose unexported function to dashboards_test package.
var WrapUpdateErrorForTest = wrapUpdateError

// DefaultDashboardListLimitForTest exposes the list command's default page size.
const DefaultDashboardListLimitForTest = defaultDashboardListLimit

// NewTestListCommand exposes the list command with an injected config loader.
func NewTestListCommand(loader GrafanaConfigLoader) *cobra.Command {
	return newListCommand(loader)
}

// NewListOptsForTest constructs listOpts with flags bound for validation tests.
func NewListOptsForTest(flags *pflag.FlagSet) *listOpts {
	opts := &listOpts{}
	opts.setup(flags)
	return opts
}

// ListOptionsForTest exposes how the list command builds its request.
func ListOptionsForTest(opts *listOpts, draftMode func() (coredashboards.DraftMode, error)) (metav1.ListOptions, string) {
	return opts.listOptions(draftMode)
}

// EmitListPaginationHintForTest exposes the pagination hint helper.
func EmitListPaginationHintForTest(w io.Writer, argv []string, list *unstructured.UnstructuredList, opts *listOpts) {
	emitListPaginationHint(w, argv, list, opts)
}

// NewTestCreateCommand exposes the create command with an injected mutation
// client and descriptor, bypassing real K8s discovery.
func NewTestCreateCommand(client DashboardMutationClient, desc resources.Descriptor) *cobra.Command {
	return newCreateCommandWithDeps(&mutationDeps{client: client, desc: desc})
}

// NewTestUpdateCommand exposes the update command with an injected mutation
// client and descriptor, bypassing real K8s discovery.
func NewTestUpdateCommand(client DashboardMutationClient, desc resources.Descriptor) *cobra.Command {
	return newUpdateCommandWithDeps(&mutationDeps{client: client, desc: desc})
}

// NewTestCreateCommandWithLoader exposes the create command with an injected
// config loader, so it resolves the dashboard version through discovery.
func NewTestCreateCommandWithLoader(loader GrafanaConfigLoader) *cobra.Command {
	return newCreateCommand(loader)
}

// NewTestUpdateCommandWithLoader exposes the update command with an injected
// config loader, so it resolves the dashboard version through discovery.
func NewTestUpdateCommandWithLoader(loader GrafanaConfigLoader) *cobra.Command {
	return newUpdateCommand(loader)
}

// NewTestCreateCommandWithDraftMode is NewTestCreateCommand with the org's
// draft mode setting read replaced by draftMode.
func NewTestCreateCommandWithDraftMode(client DashboardMutationClient, desc resources.Descriptor, draftMode func(context.Context) (coredashboards.DraftMode, error)) *cobra.Command {
	return newCreateCommandWithDeps(&mutationDeps{client: client, desc: desc, draftMode: draftMode})
}

// NewTestDeleteCommand exposes the delete command with an injected mutation
// client and descriptor, bypassing real K8s discovery.
func NewTestDeleteCommand(client DashboardMutationClient, desc resources.Descriptor) *cobra.Command {
	return newDeleteCommandWithDeps(&mutationDeps{client: client, desc: desc})
}
