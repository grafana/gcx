package errortracking

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dustin/go-humanize"
	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/cloud"
	"github.com/grafana/gcx/internal/gcxerrors"
	"github.com/grafana/gcx/internal/httputils"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/providers"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/net/publicsuffix"
)

const (
	maxUploadSize = 256 << 20
)

type upsertOpts struct {
	IO      cmdio.Options
	Project projectRef
	Release string
	Files   []string

	maps       []mapFile
	bundles    []string
	skipped    []string
	unmapped   []string
	empty      []string
	unreadable []string
	links      []string
	big        []string
	alone      []string
	same       []string
	total      int64
}

// mapFile is one map to upload, with the bundle next to it when there is one.
// The bundle lets the upload service recover method names, such as
// Checkout.pay for t.pay; a map alone still maps the file, line and column.
type mapFile struct {
	path, name, abs string
	data            []byte
	bundle          []byte
}

// isBundle reports whether a file name is a JavaScript bundle. The extensions
// are the ones sentry-cli uploads: .jsbundle and .bundle are React Native
// bundles.
func isBundle(name string) bool {
	switch filepath.Ext(name) {
	case ".js", ".mjs", ".cjs", ".jsbundle", ".bundle":
		return true
	}
	return false
}

// bundleOf returns the path of the bundle a map belongs to, or "" when the map
// is not named after a bundle.
func bundleOf(mapPath string) string {
	js, ok := strings.CutSuffix(mapPath, ".map")
	if !ok || !isBundle(js) {
		return ""
	}
	return js
}

func (o *upsertOpts) setup(flags *pflag.FlagSet) {
	o.Project.setup(flags)
	flags.StringVar(&o.Release, "release", "", "Release the maps belong to, as the SDK sends it (required)")
	flags.StringArrayVarP(&o.Files, "filename", "f", nil, "A .map file, a bundle, or a directory of them (repeatable); each map is named after its bundle plus .map, must be JSON with version and mappings, and at most 256 MiB, as is the total. Each map's bundle (x.js for x.js.map, and the same for .mjs, .cjs, .jsbundle and .bundle), from any -f input or next to the map, goes up with it (required)")
	_ = cobra.MarkFlagRequired(flags, "release")
	_ = cobra.MarkFlagRequired(flags, "filename")
	bindText(&o.IO, flags, mutationText{})
}

func (o *upsertOpts) Validate(cmd *cobra.Command) error {
	if err := o.Project.validate(cmd); err != nil {
		return err
	}
	if err := validRelease(cmd, &o.Release); err != nil {
		return err
	}
	if err := validIO(cmd, &o.IO); err != nil {
		return err
	}
	return o.collect(cmd)
}

func validRelease(cmd *cobra.Command, release *string) error {
	*release = strings.TrimSpace(*release)
	if *release == "" || *release == "." || *release == ".." {
		return usage(cmd, `--release must not be empty, "." or ".."`)
	}
	return nil
}

func isAppleDouble(name string) bool {
	return strings.HasPrefix(filepath.Base(name), "._")
}

func (o *upsertOpts) collect(cmd *cobra.Command) error {
	for _, in := range o.Files {
		if strings.TrimSpace(in) == "" {
			return usage(cmd, "-f must not be empty")
		}
	}
	for _, in := range o.Files {
		info, err := os.Stat(in)
		if err != nil {
			if _, lerr := os.Lstat(in); lerr == nil {
				return usage(cmd, fmt.Sprintf("-f %s: a link to a file that does not exist", printable(in)))
			}
			if errors.Is(err, fs.ErrNotExist) {
				return usage(cmd, fmt.Sprintf("-f %s: the file does not exist", printable(in)))
			}
			return err
		}
		switch {
		case info.IsDir():
			err = o.walk(cmd, strings.TrimRight(in, string(filepath.Separator))+string(filepath.Separator))
		case isAppleDouble(in):
			o.skipped = append(o.skipped, in)
		case isBundle(in):
			if !info.Mode().IsRegular() || info.Size() == 0 {
				return usage(cmd, fmt.Sprintf("-f %s: not a file, or empty", printable(in)))
			}
			o.bundles = append(o.bundles, in)
		case !strings.HasSuffix(in, ".map"):
			err = usage(cmd, fmt.Sprintf("-f %s: the file must be a .map file, a bundle or a directory", printable(in)))
		default:
			err = o.add(cmd, in, info)
		}
		if err != nil {
			return err
		}
	}
	switch {
	case len(o.maps) == 0 && len(o.bundles) > 0:
		return usage(cmd, "no source maps to upload: -f matched bundles but no .map files")
	case len(o.maps) == 0:
		return usage(cmd, "no source maps to upload: every -f input was skipped")
	}
	return o.pair()
}

func (o *upsertOpts) walk(cmd *cobra.Command, root string) error {
	found := 0
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if d.Type()&fs.ModeSymlink != 0 {
			if !isBundle(p) {
				o.links = append(o.links, p)
				return nil
			}
			info, err = os.Stat(p)
			if errors.Is(err, fs.ErrNotExist) {
				o.links = append(o.links, p)
				return nil
			}
			if err != nil {
				o.unreadable = append(o.unreadable, p)
				return nil //nolint:nilerr // A bundle is optional, so one that cannot be read is skipped.
			}
		}
		if err != nil {
			return err
		}
		regular := info.Mode().IsRegular() && !isAppleDouble(p)
		switch {
		case regular && isBundle(p):
			if info.Size() > 0 {
				found++
			}
			o.bundles = append(o.bundles, p)
			return nil
		case !regular || !strings.HasSuffix(p, ".map"):
			o.skipped = append(o.skipped, p)
			return nil
		}
		found++
		return o.add(cmd, p, info)
	})
	if err != nil {
		return err
	}
	if found == 0 {
		return usage(cmd, fmt.Sprintf("-f %s: no .map files or bundles in the directory", printable(strings.TrimRight(root, string(filepath.Separator)))))
	}
	return nil
}

func (o *upsertOpts) add(cmd *cobra.Command, p string, info fs.FileInfo) error {
	shown := printable(p)
	size := info.Size()
	switch {
	case !info.Mode().IsRegular() || size == 0:
		return usage(cmd, fmt.Sprintf("-f %s: not a file, or empty", shown))
	case size > maxUploadSize:
		return usage(cmd, fmt.Sprintf("-f %s: %d bytes is over the 256 MiB limit", shown, size))
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return err
	}
	name := filepath.Base(p)
	for _, m := range o.maps {
		if m.abs == abs {
			return nil
		}
		if m.name == name {
			return usage(cmd, fmt.Sprintf("-f: %s and %s are both named %s, and the upload names each map by its file name", printable(m.path), shown, printable(name)),
				"Upload them in separate releases, or rename one")
		}
	}
	if o.total += size; o.total > maxUploadSize {
		return usage(cmd, "-f: the maps add up to over the 256 MiB limit at "+shown)
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if why := mapProblem(data); why != "" {
		return usage(cmd, fmt.Sprintf("-f %s: not a source map (%s)", shown, why))
	}
	o.maps = append(o.maps, mapFile{path: p, name: name, abs: abs, data: data})
	return nil
}

func (o *upsertOpts) pair() error {
	for _, m := range o.maps {
		o.sibling(bundleOf(m.path))
	}
	type candidate struct {
		path, abs, names string
		used             bool
	}
	var bundles []candidate
	seen := map[string]bool{}
	for _, p := range o.bundles {
		abs, err := filepath.Abs(p)
		if err != nil {
			return err
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		info, err := os.Stat(p)
		if err != nil {
			return err
		}
		if info.Size() == 0 {
			o.empty = append(o.empty, p)
			continue
		}
		names, err := namedMap(p)
		if err != nil {
			o.unreadable = append(o.unreadable, p)
			continue
		}
		bundles = append(bundles, candidate{path: p, abs: abs, names: names})
	}
	mapAbs := map[string]bool{}
	for _, m := range o.maps {
		mapAbs[m.abs] = true
	}
	for i, m := range o.maps {
		name := bundleOf(m.name)
		if name == "" {
			continue
		}
		pick, near := -1, -1
		var far []int
		for j, c := range bundles {
			switch {
			case c.names == m.abs:
				if pick < 0 {
					pick = j
				}
			case mapAbs[c.names] || filepath.Base(c.path) != name:
			case filepath.Dir(c.abs) == filepath.Dir(m.abs):
				near = j
			default:
				far = append(far, j)
			}
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(m.path), name)); err == nil && near < 0 {
			far = nil
		}
		switch {
		case pick >= 0:
		case near >= 0:
			pick = near
		case len(far) == 1:
			pick = far[0]
		case len(far) > 1:
			for _, j := range far {
				bundles[j].used = true
				o.same = append(o.same, bundles[j].path)
			}
			continue
		default:
			named := func(l string) bool { return filepath.Base(l) == name }
			if !slices.ContainsFunc(o.links, named) && !slices.ContainsFunc(o.empty, named) && !slices.ContainsFunc(o.unreadable, named) {
				o.alone = append(o.alone, m.name)
			}
			continue
		}
		bundles[pick].used = true
		bundle, err := o.bundle(bundles[pick].path)
		if err != nil {
			return err
		}
		o.maps[i].bundle = bundle
	}
	for _, c := range bundles {
		if !c.used {
			o.unmapped = append(o.unmapped, c.path)
		}
	}
	return nil
}

func namedMap(p string) (string, error) {
	info, err := os.Stat(p)
	if err != nil || info.Size() > maxUploadSize {
		return "", err
	}
	data, err := os.ReadFile(p)
	if err != nil || !utf8.Valid(data) {
		return "", err
	}
	const key, space = "sourceMappingURL=", " \t\n\f\r"
	end := len(data)
	for {
		i := bytes.LastIndex(data[:end], []byte(key))
		if i < 4 {
			return "", nil
		}
		if prefix := string(data[i-4 : i]); prefix != "//# " && prefix != "//@ " {
			end = i
			continue
		}
		ref := bytes.TrimLeft(data[i+len(key):], space)
		if j := bytes.IndexAny(ref, space); j >= 0 {
			ref = ref[:j]
		}
		ref, _, _ = bytes.Cut(ref, []byte("?"))
		ref, _, _ = bytes.Cut(ref, []byte("#"))
		if len(ref) == 0 {
			return "", nil
		}
		loc := string(ref)
		if !filepath.IsAbs(loc) {
			loc = filepath.Join(filepath.Dir(p), loc)
		}
		return filepath.Abs(loc)
	}
}

func (o *upsertOpts) sibling(p string) {
	if p == "" {
		return
	}
	info, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		if !slices.Contains(o.unreadable, p) {
			o.unreadable = append(o.unreadable, p)
		}
	case info.Mode().IsRegular():
		o.bundles = append(o.bundles, p)
	}
}

// bundle reads a map's bundle. A bundle that is over the size limit is not
// sent, so it never fails an upload of maps that fit.
func (o *upsertOpts) bundle(p string) ([]byte, error) {
	info, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if info.Size() > maxUploadSize || o.total+info.Size() > maxUploadSize {
		o.big = append(o.big, p)
		return nil, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	o.total += int64(len(data))
	return data, nil
}

// notNull records whether a JSON value is present and not null without keeping
// a copy of it, since a source map's mappings are most of the file.
type notNull bool

func (n *notNull) UnmarshalJSON(b []byte) error {
	*n = string(b) != "null"
	return nil
}

func mapProblem(data []byte) string {
	var m struct {
		Version  json.RawMessage `json:"version"`
		Mappings notNull         `json:"mappings"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		if _, ok := errors.AsType[*json.SyntaxError](err); ok {
			return "not JSON"
		}
		return "not a JSON object"
	}
	switch {
	case len(m.Version) == 0 || string(m.Version) == "null":
		return `no "version"`
	case !bool(m.Mappings):
		return `no "mappings"`
	}
	return ""
}

func (o *upsertOpts) uploaded() []uploadedMap {
	files := make([]uploadedMap, len(o.maps))
	for i, m := range o.maps {
		files[i] = uploadedMap{File: m.name, Bundle: strings.TrimSuffix(m.name, ".map"), Size: int64(len(m.data)), BundleSize: int64(len(m.bundle))}
	}
	return files
}

func newUpsertCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &upsertOpts{}
	cmd := &cobra.Command{
		Use:   "upsert",
		Short: "Upload the source maps of one release.",
		Long: `Upload the source maps of one release to an Error Tracking project,
replacing maps with the same name in that release. -f takes .map files,
bundles and directories (links to anything but a bundle, and other files in
them, are skipped with a warning); every map is checked before anything is
sent.

Each map's bundle goes up with it: main.js with main.js.map, and the same for
.mjs, .cjs and the React Native .jsbundle and .bundle. For each map, gcx takes
the bundle whose //# sourceMappingURL= comment names the map, else the bundle
next to the map, else a bundle of that name from another -f file or
directory, so the maps and the bundles can be in different directories. With
the bundle, frames show method names such as Checkout.pay instead of the
minified t.pay. With only the map, the file, line and column are still mapped
and frames keep the names the map alone gives; gcx warns about the maps whose
bundles it did not find. A bundle without a map is not sent. A bundle that is
over the 256 MiB limit is left out with a warning while its map still goes
up, and so are two bundles of the same name from other directories, since
gcx cannot tell which one the map needs. sourcemaps status shows whether the
names are ready. gcx warns when none of the uploaded bundles contains the
release, since an event carries the release only if the app's code sets it.

The upload uses a Cloud token with the sourcemaps:write scope
(cloud.<name>.token or GRAFANA_CLOUD_TOKEN), plus
stacks:read to look up the stack and confirm its address. The upload host must
share the Grafana server's registrable domain, which a custom domain normally
does not. For Frontend Observability apps, use gcx frontend apps
apply-sourcemap. ` + noDryRun,
		Example: `  # Upload every map in a build directory, with the bundle next to each.
  gcx error-tracking sourcemaps upsert --project 314 --release v1.2.3 -f dist/

  # Upload several maps.
  gcx error-tracking sourcemaps upsert --project 314 --release v1.2.3 -f main.3f2a1c.js.map -f vendor.9b1e.js.map

  # Upload maps and bundles that the build writes to different directories.
  gcx error-tracking sourcemaps upsert --project 314 --release v1.2.3 -f build/maps/ -f build/js/

  # Upload from CI with the Cloud token in the environment.
  GRAFANA_CLOUD_TOKEN=<token> \
  gcx et sourcemaps upsert --project 314 --release "$RELEASE" -f dist/

  # As an agent: the names of the maps that went up.
  gcx error-tracking sourcemaps upsert --project 314 --release v1.2.3 -f dist/ -o json --jq '.files[].file'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			ctx := cmd.Context()
			c, site, err := uploadSiteFor(cmd, loader, &opts.Project, "uploading source maps")
			if err != nil {
				return err
			}
			if err := upload(ctx, site, opts); err != nil {
				return err
			}
			m := sourceMapMutation{mutationBase: c.mutation("uploaded", "SourceMap", 0, true)}
			m.Release = opts.Release
			m.Files, m.Skipped, m.SkippedLinks, m.SkippedBundles, m.Host = opts.uploaded(), slices.Concat(opts.skipped, opts.empty, opts.unreadable, opts.unmapped), opts.links, slices.Concat(opts.big, opts.same), site.host
			noun := "source maps"
			if len(m.Files) == 1 {
				noun = "source map"
			}
			m.text = fmt.Sprintf("Uploaded %d %s for release %s to %s", len(m.Files), noun, printable(opts.Release), c.projectShown())
			if err := emit(cmd, &opts.IO, m); err != nil {
				return err
			}
			if len(opts.skipped) > 0 {
				files := "files that are not source maps"
				if len(opts.skipped) == 1 {
					files = "file that is not a source map"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s: %s", len(opts.skipped), files, printable(joinShort(opts.skipped))))
			}
			if len(opts.unmapped) > 0 {
				bundles := "bundles that have no map"
				if len(opts.unmapped) == 1 {
					bundles = "bundle that has no map"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s: %s", len(opts.unmapped), bundles, printable(joinShort(opts.unmapped))))
			}
			if len(opts.empty) > 0 {
				bundles := "empty bundles"
				if len(opts.empty) == 1 {
					bundles = "empty bundle"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s: %s", len(opts.empty), bundles, printable(joinShort(opts.empty))))
			}
			if len(opts.unreadable) > 0 {
				bundles := "unreadable bundles"
				if len(opts.unreadable) == 1 {
					bundles = "unreadable bundle"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s: %s", len(opts.unreadable), bundles, printable(joinShort(opts.unreadable))))
			}
			if len(m.SkippedLinks) > 0 {
				links := "links"
				if len(m.SkippedLinks) == 1 {
					links = "link"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s, since links are not followed: %s", len(m.SkippedLinks), links, printable(joinShort(m.SkippedLinks))))
			}
			if len(opts.big) > 0 {
				bundles := "bundles that are over the 256 MiB limit; the maps went up without them"
				if len(opts.big) == 1 {
					bundles = "bundle that is over the 256 MiB limit; the map went up without it"
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d %s: %s",
					len(opts.big), bundles, printable(joinShort(opts.big))))
			}
			if len(opts.same) > 0 {
				cmdio.EmitWarn(cmd.ErrOrStderr(), fmt.Sprintf("skipped %d bundles that share a file name, so their maps went up without them: %s",
					len(opts.same), printable(joinShort(opts.same))))
			}
			if n := len(opts.alone); n > 0 {
				status := cmdio.ShellCommand([]string{"gcx", "error-tracking", "sourcemaps", "status", "--project", c.projectArg(), "--release", opts.Release})
				warning := fmt.Sprintf("Uploaded %d maps without their bundles. Stack traces from those bundles show minified method names. "+
					"Add the bundles to the files passed with -f to see the method names from your source code. To see which maps, run: %s", n, status)
				if n == 1 {
					warning = "Uploaded 1 map without its bundle. Stack traces from that bundle show minified method names. " +
						"Add the bundle to the files passed with -f to see the method names from your source code. To see which map, run: " + status
				}
				cmdio.EmitWarn(cmd.ErrOrStderr(), printable(warning))
			}
			sent := slices.ContainsFunc(opts.maps, func(m mapFile) bool { return m.bundle != nil })
			if sent && !slices.ContainsFunc(opts.maps, func(m mapFile) bool { return bytes.Contains(m.bundle, []byte(opts.Release)) }) {
				cmdio.EmitWarn(cmd.ErrOrStderr(), printable(fmt.Sprintf("None of the uploaded bundles contains release %s. "+
					"An event carries the release only if the app's code sets it, so frames from this build stay minified "+
					"unless the build writes the release into the bundle. Ignore this if the app sets its release at runtime.", opts.Release)))
			}
			return nil
		},
		Annotations: map[string]string{agent.AnnotationTokenCost: "small", agent.AnnotationLLMHint: "--project 314 --release <release> -f <dir> -o json"},
	}
	opts.setup(cmd.Flags())
	return cmd
}

func uploadTable() cmdio.Table[uploadedMap] {
	return cmdio.Table[uploadedMap]{Columns: []cmdio.Column[uploadedMap]{
		{Header: "FILE", Content: func(m uploadedMap) string { return m.File }},
		{Header: "BUNDLE", Content: func(m uploadedMap) string { return m.Bundle }},
		{Header: "SIZE", Content: func(m uploadedMap) string { return humanize.IBytes(uint64(max(m.Size, 0))) }},
		{Header: "BUNDLE SIZE", Content: func(m uploadedMap) string {
			if m.BundleSize <= 0 {
				return "-"
			}
			return humanize.IBytes(uint64(m.BundleSize))
		}},
	}}
}

type uploadSite struct {
	base, host string
	stackID    int64
	token      string
}

func uploadSiteFor(cmd *cobra.Command, loader *providers.ConfigLoader, ref *projectRef, doing string) (*client, uploadSite, error) {
	ctx := cmd.Context()
	snapshot, err := loader.LoadDirectProviderSnapshot(ctx, providers.DirectProviderPolicy{
		ProviderName:    providerName,
		RejectAutoLocal: true,
	})
	if err != nil {
		return nil, uploadSite{}, err
	}
	if snapshot.GrafanaConfig == nil {
		return nil, uploadSite{}, configError(doing+" needs the context's Grafana server to read the project",
			"gcx config set stacks.<name>.grafana.server <url>")
	}
	stackID, token, cloudStack, err := uploadAuth(ctx, cmd.ErrOrStderr(), snapshot)
	if err != nil {
		return nil, uploadSite{}, err
	}
	c, err := newClientFor(*snapshot.GrafanaConfig)
	if err != nil {
		return nil, uploadSite{}, err
	}
	id, err := ref.resolve(ctx, loader, c)
	if err != nil {
		return nil, uploadSite{}, err
	}
	p, err := c.getProject(ctx, id)
	if err != nil {
		return nil, uploadSite{}, err
	}
	c.knowProject(id, p.Name)
	base, host, err := uploadURL(p.SourceMapUploadURL)
	if err != nil {
		return nil, uploadSite{}, err
	}
	if err := sameSite(host, snapshot.GrafanaConfig.GrafanaURL, cloudStack); err != nil {
		return nil, uploadSite{}, err
	}
	return c, uploadSite{base: base, host: host, stackID: stackID, token: token}, nil
}

func (s uploadSite) send(ctx context.Context, what, method, endpoint string, body io.Reader, contentType string, timeout time.Duration) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Authorization", fmt.Sprintf("Bearer %d:%s", s.stackID, s.token))

	// No payload dump on purpose: --insecure-log-http-payload would dump the
	// Cloud token in Authorization and the uploaded maps.
	resp, err := httputils.NewClient(ctx, httputils.ClientOpts{
		OmitPayloadDump: true,
		Timeout:         timeout,
		DisableRetry:    true,
		CheckRedirect:   func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("error tracking: %s: %w", what, err)
	}
	if loc := resp.Header.Get("Location"); resp.StatusCode/100 == 3 && loc != "" {
		resp.Body.Close()
		return nil, fmt.Errorf("error tracking: the upload address redirects to %q (HTTP %d)", loc, resp.StatusCode)
	}
	return resp, nil
}

func (s uploadSite) refused(resp *http.Response, err error, what string) error {
	details := fmt.Sprintf("The upload host refused %s for stack %d (HTTP %d)", what, s.stackID, resp.StatusCode)
	if status, ok := errors.AsType[*gcxerrors.HTTPStatusError](err); ok && status.ServerMessage != "" {
		details += ": " + status.ServerMessage
	}
	return &gcxerrors.DetailedError{
		Summary: gcxerrors.SummaryAuthorizationFailed,
		Details: details,
		Suggestions: []string{
			fmt.Sprintf("Use a Cloud token with the sourcemaps:write scope for stack %d", s.stackID),
			"Check that the context's Grafana server is the stack the token belongs to",
		},
		ExitCode: new(gcxerrors.ExitAuthFailure),
	}
}

func uploadAuth(ctx context.Context, stderr io.Writer, snapshot providers.DirectProviderSnapshot) (int64, string, bool, error) {
	cloud, err := snapshot.ResolveCloudConfig(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return 0, "", false, err
		}
		status := httpStatusOf(err)
		if _, lookup := errors.AsType[*providers.StackLookupError](err); status == 0 && !lookup {
			return 0, "", false, configError(printable(err.Error()),
				"Log in to Grafana Cloud: gcx cloud login",
				"Or set GRAFANA_CLOUD_TOKEN to a Cloud token with the sourcemaps:write and stacks:read scopes")
		}
		d := &gcxerrors.DetailedError{Summary: gcxerrors.SummaryAPIError, Details: printable(err.Error())}
		if status != 0 {
			d.Details = fmt.Sprintf("Grafana Cloud stack lookup failed (HTTP %d)", status)
		}
		switch status {
		case http.StatusUnauthorized:
			d.Summary, d.ExitCode = gcxerrors.SummaryAuthenticationFailed, new(gcxerrors.ExitAuthFailure)
		case http.StatusForbidden:
			d.Summary, d.ExitCode = gcxerrors.SummaryAuthorizationFailed, new(gcxerrors.ExitAuthFailure)
		}
		return 0, "", false, d
	}
	stackID := snapshot.GrafanaConfig.StackID()
	if stackID == 0 {
		stackID = int64(cloud.Stack.ID)
	}
	if stackID == 0 {
		return 0, "", false, configError("the stack ID is unknown, so the upload cannot be authorized",
			"Set it: gcx config set stacks.<name>.grafana.stack-id <stack-id>",
			"Or name the stack so gcx can look it up: gcx config set stacks.<name>.slug <stack-slug>, or set GRAFANA_CLOUD_STACK")
	}
	stackHost, grafanaHost := hostOf(cloud.Stack.URL), hostOf(snapshot.GrafanaConfig.GrafanaURL)
	if stackHost == "" && strings.TrimSpace(cloud.Stack.URL) != "" {
		cmdio.EmitWarn(stderr, fmt.Sprintf("uploading for the Cloud stack %s (ID %d), whose URL could not be read to compare with the Grafana server %s",
			printable(cloud.Stack.Slug), cloud.Stack.ID, printable(grafanaHost)))
	}
	if stackHost != "" && grafanaHost != "" && stackHost != grafanaHost {
		cmdio.EmitWarn(stderr, fmt.Sprintf("uploading for the Cloud stack %s (ID %d) at %s, which differs from the Grafana server %s",
			printable(cloud.Stack.Slug), cloud.Stack.ID, printable(stackHost), printable(grafanaHost)))
	}
	return stackID, cloud.Token, int64(cloud.Stack.ID) == stackID && stackHost != "" && stackHost == grafanaHost, nil
}

func httpStatusOf(err error) int {
	if e, ok := errors.AsType[*gcxerrors.HTTPStatusError](err); ok {
		return e.Status
	}
	if e, ok := errors.AsType[*cloud.GCOMHTTPError](err); ok {
		return e.Status
	}
	return 0
}

func hostOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func uploadURL(raw string) (string, string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	if base == "" {
		return "", "", &gcxerrors.DetailedError{
			Summary: gcxerrors.SummaryEndpointNotAvailable,
			Details: "This Grafana deployment has no source map upload service set up, so source maps cannot be uploaded.\nAsk your Grafana administrator or Grafana Labs account team to set it up.",
		}
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || strings.ContainsAny(base, "?#") ||
		(u.Scheme != "https" && (u.Scheme != "http" || !isLoopback(u.Hostname()))) {
		return "", "", errors.New("error tracking: the project's upload address is not an https URL without a query, fragment or user info (http only for localhost)")
	}
	return base, u.Host, nil
}

func sameSite(uploadHost, grafana string, cloudStack bool) error {
	upload, server := hostOf("https://"+uploadHost), hostOf(grafana)
	if isLoopback(upload) && isLoopback(server) {
		return nil
	}
	if upload == server {
		return nil
	}
	if net.ParseIP(server) == nil && net.ParseIP(upload) == nil {
		site, err := publicsuffix.EffectiveTLDPlusOne(server)
		if other, err2 := publicsuffix.EffectiveTLDPlusOne(upload); err == nil && err2 == nil && site == other {
			return nil
		}
		if suffix, icann := publicsuffix.PublicSuffix(server); !icann && cloudStack && siblingUnder(upload, suffix) {
			return nil
		}
	}
	return configError(fmt.Sprintf("the project's upload address is on %s, outside the domain of the Grafana server %s, so the Cloud token is not sent", printable(upload), printable(server)),
		"Upload through a context whose Grafana server is the stack's own address, not a custom domain")
}

func siblingUnder(host, suffix string) bool {
	label, ok := strings.CutSuffix(host, "."+suffix)
	if !ok || label == "" || strings.Contains(label, ".") {
		return false
	}
	own, _ := publicsuffix.PublicSuffix(host)
	return own == suffix
}

func isLoopback(host string) bool {
	return host == "localhost" || net.ParseIP(host).IsLoopback()
}

func (o *upsertOpts) payload(endpoint string) (string, io.Reader, string, error) {
	if len(o.maps) == 1 && o.maps[0].bundle == nil {
		m := o.maps[0]
		return endpoint + "?file=" + url.QueryEscape(m.name), bytes.NewReader(m.data), "application/json", nil
	}
	data, err := pack(o.maps)
	if err != nil {
		return "", nil, "", err
	}
	return endpoint, bytes.NewReader(data), "application/gzip", nil
}

func pack(maps []mapFile) ([]byte, error) {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	add := func(name string, data []byte) error {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o644, Size: int64(len(data))}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		return err
	}
	for _, m := range maps {
		if err := add(m.name, m.data); err != nil {
			return nil, err
		}
		if m.bundle == nil {
			continue
		}
		if err := add(strings.TrimSuffix(m.name, ".map"), m.bundle); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func upload(ctx context.Context, site uploadSite, opts *upsertOpts) error {
	endpoint, body, contentType, err := opts.payload(site.base + "/" + url.PathEscape(opts.Release))
	if err != nil {
		return err
	}
	resp, err := site.send(ctx, "upload source maps", http.MethodPost, endpoint, body, contentType, 5*time.Minute)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		err := statusError(resp, errorBody(resp))
		if resp.StatusCode != http.StatusUnauthorized && resp.StatusCode != http.StatusForbidden {
			return err
		}
		return site.refused(resp, err, "the source maps")
	}
	return nil
}

func configError(details string, suggestions ...string) *gcxerrors.DetailedError {
	return &gcxerrors.DetailedError{Summary: gcxerrors.SummaryInvalidConfiguration, Details: details, Suggestions: suggestions}
}

type sourceMap struct {
	Release    string `json:"release"`
	File       string `json:"file"`
	UploadedAt string `json:"uploadedAt"`
}

type sourcemapsListOpts struct {
	IO      cmdio.Options
	Project projectRef
	Release string
	Limit   int
}

func (o *sourcemapsListOpts) setup(flags *pflag.FlagSet) {
	o.Project.setup(flags)
	flags.StringVar(&o.Release, "release", "", "Only the maps of this release, matched exactly")
	flags.IntVar(&o.Limit, "limit", 50, "Maximum number of source maps to show. 0 shows every map")
	bindListTable(&o.IO, flags, cmdio.Table[sourceMap]{Columns: []cmdio.Column[sourceMap]{
		{Header: "RELEASE", Content: func(m sourceMap) string { return m.Release }},
		{Header: "FILE", Content: func(m sourceMap) string { return m.File }},
		{Header: "UPLOADED", Visible: when, Content: func(m sourceMap) string { return m.UploadedAt }},
	}})
}

func (o *sourcemapsListOpts) Validate(cmd *cobra.Command) error {
	if err := o.Project.validate(cmd); err != nil {
		return err
	}
	if err := nonEmpty(cmd, "release"); err != nil {
		return err
	}
	o.Release = strings.TrimSpace(o.Release)
	if o.Limit < 0 {
		return usage(cmd, fmt.Sprintf("invalid --limit %d: must be >= 0 (0 shows every map)", o.Limit))
	}
	return validIO(cmd, &o.IO)
}

func newSourcemapsListCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &sourcemapsListOpts{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the source maps uploaded to an Error Tracking project.",
		Long: `List the source maps uploaded to an Error Tracking project, newest first:
the release each belongs to, its file name and when it arrived. --release
keeps the maps of one release.

The command follows the API's pages until it has --limit maps; --limit 0
shows every map. JSON and YAML output is a gcx.list envelope: the maps are
under .items, and a list cut off at --limit says so in .metadata and on stderr
with a command that shows more. An empty list can also mean the deployment
has no source map upload service.`,
		Example: `  # The latest uploads.
  gcx error-tracking sourcemaps list --project 314

  # Check a release's maps arrived.
  gcx et sourcemaps list --project checkout-api --release v1.2.3 --limit 0

  # As an agent: the file names of one release.
  gcx error-tracking sourcemaps list --project 314 --release v1.2.3 --limit 0 --json release,file`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			ctx := cmd.Context()
			c, id, err := connect(ctx, loader, &opts.Project, nil)
			if err != nil {
				return err
			}
			query := url.Values{}
			if opts.Release != "" {
				query.Set("release", opts.Release)
			}
			// The source map list takes release, search and cursor but no page
			// size, so the computed size goes unused; collectPages still stops
			// once it has --limit maps.
			items, hasMore, err := collectPages(ctx, opts.Limit, func(ctx context.Context, cursor string, _ int) ([]sourceMap, string, error) {
				q := maps.Clone(query)
				if cursor != "" {
					q.Set("cursor", cursor)
				}
				var page struct {
					SourceMaps []sourceMap `json:"sourcemaps"`
					NextCursor string      `json:"nextCursor"`
				}
				err := c.do(ctx, http.MethodGet, routePath("projects", id, "sourcemaps"), q, nil, &page)
				return page.SourceMaps, page.NextCursor, err
			})
			if err != nil {
				return err
			}
			if err := encodeList(cmd, c, &opts.IO, items, cmdio.PagedList(len(items), opts.Limit, hasMore, 0), cmdio.ListOptions{FilterFlags: []string{"release"}}); err != nil {
				return err
			}
			if opts.IO.JSONDiscovery {
				return nil
			}
			w := cmd.ErrOrStderr()
			if len(items) > 0 {
				return nil
			}
			if opts.Release != "" {
				release := printable(opts.Release)
				say(w, fmt.Sprintf("No source maps for release %s in %s; upload them", release, c.projectShown()),
					et("sourcemaps", "upsert", "--project", strconv.FormatInt(id, 10), "--release", release, "-f", dirSlot))
				return nil
			}
			say(w, fmt.Sprintf("No source maps in %s; upload some", c.projectShown()),
				fmt.Sprintf("gcx error-tracking sourcemaps upsert --project %d --release <release> -f <dir>", id))
			return nil
		},
		Annotations: map[string]string{agent.AnnotationTokenCost: "medium", agent.AnnotationLLMHint: "--project 314 --release v1.2.3 --json release,file"},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type nameStatus struct {
	File   string `json:"file"`
	Names  string `json:"names"`
	Reason string `json:"reason,omitempty"`
}

type sourcemapsStatusOpts struct {
	IO      cmdio.Options
	Project projectRef
	Release string
	Wait    time.Duration
}

// statusPoll is how often status --wait asks again.
const statusPoll = 5 * time.Second

func (o *sourcemapsStatusOpts) setup(flags *pflag.FlagSet) {
	o.Project.setup(flags)
	flags.StringVar(&o.Release, "release", "", "Release whose maps to check, as the SDK sends it (required)")
	flags.DurationVar(&o.Wait, "wait", 0, "Wait up to this long, such as 10m, until no map is waiting; fails if one still is or one failed")
	_ = cobra.MarkFlagRequired(flags, "release")
	bindListTable(&o.IO, flags, cmdio.Table[nameStatus]{Columns: []cmdio.Column[nameStatus]{
		{Header: "FILE", Content: func(n nameStatus) string { return n.File }},
		{Header: "NAMES", Content: func(n nameStatus) string { return n.Names }},
		{Header: "REASON", Content: func(n nameStatus) string { return cmp.Or(n.Reason, "-") }},
	}})
}

func (o *sourcemapsStatusOpts) Validate(cmd *cobra.Command) error {
	if err := o.Project.validate(cmd); err != nil {
		return err
	}
	if err := validRelease(cmd, &o.Release); err != nil {
		return err
	}
	if o.Wait < 0 {
		return usage(cmd, fmt.Sprintf("invalid --wait %s: must be >= 0", o.Wait))
	}
	return validIO(cmd, &o.IO)
}

func newSourcemapsStatusCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &sourcemapsStatusOpts{}
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether the source maps of one release have method names.",
		Long: `Show, for each source map of one release, whether Error Tracking has the
method names from its bundle, such as Checkout.pay for the minified t.pay:
waiting (the bundle is queued), ready, failed (with the reason, such as a
bundle that does not parse) or none (no names, usually because no bundle went
up with the map). A ready map can also carry the reason a newer bundle failed;
the names from the earlier bundle stay. It uses the context's Grafana sign-in
or token, as sourcemaps list does, not the Cloud token upsert needs.

Names are built after the upload, usually within a minute. --wait asks again
until no map is waiting, then shows the maps; it fails if one still is when
the time is up, or if one failed.`,
		Example: `  # The method names of a release's maps.
  gcx error-tracking sourcemaps status --project 314 --release v1.2.3

  # Right after an upload in CI: wait for the names before the deploy.
  gcx et sourcemaps status --project checkout-api --release "$RELEASE" --wait 10m

  # As an agent: the maps whose names failed, and why.
  gcx error-tracking sourcemaps status --project 314 --release v1.2.3 -o json --jq '.items[] | select(.names == "failed")'`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			ctx := cmd.Context()
			c, id, err := connect(ctx, loader, &opts.Project, nil)
			if err != nil {
				return err
			}
			// The project is read first so that a not found from the status
			// route can only mean the release has no maps.
			if opts.Project.name == "" {
				p, err := c.getProject(ctx, id)
				if err != nil {
					return err
				}
				c.knowProject(p.ID, p.Name)
			}
			deadline := time.Now().Add(opts.Wait)
			for {
				var out struct {
					Files []nameStatus `json:"files"`
				}
				err = c.do(ctx, http.MethodGet, routePath("projects", id, "sourcemaps", "status"), url.Values{"release": {opts.Release}}, nil, &out)
				if d, ok := errors.AsType[*gcxerrors.DetailedError](err); ok && d.Summary == gcxerrors.SummaryResourceNotFound {
					return &gcxerrors.DetailedError{
						Summary:     gcxerrors.SummaryResourceNotFound,
						Details:     fmt.Sprintf("Error Tracking has no source maps for release %s in %s", printable(opts.Release), c.projectShown()),
						Suggestions: []string{"See the project's maps and their releases: " + et("sourcemaps", "list", "--project", strconv.FormatInt(id, 10))},
					}
				}
				if err != nil {
					return err
				}
				if opts.Wait == 0 {
					return encodeItems(cmd, &opts.IO, out.Files)
				}
				if !slices.ContainsFunc(out.Files, func(n nameStatus) bool { return n.Names == "waiting" }) {
					var failed []string
					for _, n := range out.Files {
						if n.Names == "failed" {
							failed = append(failed, fmt.Sprintf("%s (%s)", n.File, cmp.Or(n.Reason, "no reason given")))
						}
					}
					if len(failed) == 0 {
						return encodeItems(cmd, &opts.IO, out.Files)
					}
					return &gcxerrors.DetailedError{
						Summary:     "Source map names failed",
						Details:     printable(fmt.Sprintf("Source maps of release %s in %s have no method names: %s", opts.Release, c.projectShown(), strings.Join(failed, ", "))),
						Suggestions: []string{"Fix the bundles, upload them again, and see each map's reason: " + et("sourcemaps", "status", "--project", strconv.FormatInt(id, 10), "--release", opts.Release)},
					}
				}
				left := time.Until(deadline)
				if left <= 0 {
					return &gcxerrors.DetailedError{
						Summary:     "Source map names were not ready in time",
						Details:     fmt.Sprintf("Source maps of release %s in %s are still waiting for their names after %s", printable(opts.Release), c.projectShown(), opts.Wait),
						Suggestions: []string{"See which maps are waiting: " + et("sourcemaps", "status", "--project", strconv.FormatInt(id, 10), "--release", opts.Release)},
					}
				}
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(min(statusPoll, left)):
				}
			}
		},
		Annotations: map[string]string{agent.AnnotationTokenCost: "medium", agent.AnnotationLLMHint: "--project 314 --release v1.2.3 -o json"},
	}
	opts.setup(cmd.Flags())
	return cmd
}

type sourcemapsDeleteOpts struct {
	IO      cmdio.Options
	Project projectRef
	Release string
	File    string
	Force   bool
}

func (o *sourcemapsDeleteOpts) setup(flags *pflag.FlagSet) {
	o.Project.setup(flags)
	flags.StringVar(&o.Release, "release", "", "Release whose maps to delete, matched exactly (required)")
	flags.StringVar(&o.File, "file", "", "Delete only this map of the release, its file name from sourcemaps list")
	flags.BoolVar(&o.Force, "force", false, "Delete without asking")
	_ = cobra.MarkFlagRequired(flags, "release")
	bindText(&o.IO, flags, mutationText{})
}

func (o *sourcemapsDeleteOpts) Validate(cmd *cobra.Command) error {
	if err := o.Project.validate(cmd); err != nil {
		return err
	}
	if err := nonEmpty(cmd, "release", "file"); err != nil {
		return err
	}
	o.Release, o.File = strings.TrimSpace(o.Release), strings.TrimSpace(o.File)
	if strings.Contains(o.File, "/") {
		return usage(cmd, fmt.Sprintf("--file %s: a file name, without a directory", printable(o.File)),
			"See the release's file names: "+et("sourcemaps", "list", "--project", projectOf(cmd), "--release", printable(o.Release), "--limit", "0"))
	}
	return validIO(cmd, &o.IO)
}

func (o *sourcemapsDeleteOpts) what() string {
	if o.File != "" {
		return fmt.Sprintf("source map %s of release %s", o.File, o.Release)
	}
	return "every source map of release " + o.Release
}

func newSourcemapsDeleteCommand(loader *providers.ConfigLoader) *cobra.Command {
	opts := &sourcemapsDeleteOpts{}
	cmd := &cobra.Command{
		Use:   "delete",
		Short: "Delete the source maps of one release.",
		Long: `Delete every source map uploaded to an Error Tracking project under one
release, or with --file only one of them. --release is always required, so a
whole project's maps cannot be deleted at once. The maps leave sourcemaps list
at once, though ingest may keep using a cached map for about a minute. Other
releases keep their maps, even identical files, and the release can be
uploaded again afterwards. A delete that matches nothing
succeeds with changed false and says so on stderr. It uses the context's
Grafana sign-in or token, not the Cloud token upsert needs.

gcx asks first; --force or GCX_AUTO_APPROVE skips the question, agent mode
refuses without one of them, and declining exits 5. ` + noDryRun,
		Example: `  # Delete a release's maps, after a prompt.
  gcx error-tracking sourcemaps delete --project 314 --release v1.2.3

  # Delete one map of the release.
  gcx et sourcemaps delete --project 314 --release v1.2.3 --file main.3f2a1c.js.map --force

  # As an agent: delete without a prompt and read how many went.
  gcx error-tracking sourcemaps delete --project 314 --release v1.2.3 --force -o json --jq .deleted`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := opts.Validate(cmd); err != nil {
				return err
			}
			force, err := deleteBypass(cmd, opts.Force)
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			c, id, err := connect(ctx, loader, &opts.Project, nil)
			if err != nil {
				return err
			}
			if !force {
				if opts.Project.name == "" {
					p, err := c.getProject(ctx, id)
					if err != nil {
						return err
					}
					c.knowProject(p.ID, p.Name)
				}
				if err := confirm(cmd, fmt.Sprintf("Delete %s in Error Tracking %s?", opts.what(), c.projectShown()),
					"delete cancelled", "The prompt was declined; no source maps were deleted."); err != nil {
					return err
				}
			}
			q := url.Values{"release": {opts.Release}}
			if opts.File != "" {
				q.Set("file", opts.File)
			}
			var out struct {
				Deleted int `json:"deleted"`
			}
			project := strconv.FormatInt(id, 10)
			release := et("sourcemaps", "list", "--project", project, "--release", printable(opts.Release), "--limit", "0")
			if err := c.do(ctx, http.MethodDelete, routePath("projects", id, "sourcemaps"), q, nil, &out); err != nil {
				return badRequest(err, "See the release's maps: "+release)
			}
			m := sourceMapDeleteMutation{mutationBase: c.mutation("deleted", "SourceMap", 0, out.Deleted > 0),
				Release: opts.Release, File: opts.File, Deleted: out.Deleted}
			if out.Deleted == 0 {
				m.text = fmt.Sprintf("Nothing to delete: %s has no %s", c.projectShown(), strings.TrimPrefix(opts.what(), "every "))
				if opts.File != "" {
					return emit(cmd, &opts.IO, m, hint{"No source map matched, so nothing was deleted; see the release's maps", release})
				}
				return emit(cmd, &opts.IO, m, hint{"No source map matched, so nothing was deleted; see the project's maps", et("sourcemaps", "list", "--project", project)})
			}
			noun := "source maps"
			if out.Deleted == 1 {
				noun = "source map"
			}
			m.text = fmt.Sprintf("Deleted %d %s of release %s from %s", out.Deleted, noun, opts.Release, c.projectShown())
			return emit(cmd, &opts.IO, m)
		},
		Annotations: map[string]string{agent.AnnotationTokenCost: "small", agent.AnnotationLLMHint: "--project 314 --release <release> --force -o json"},
	}
	opts.setup(cmd.Flags())
	return cmd
}
