package errortracking

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/gcxerrors"
	cmdio "github.com/grafana/gcx/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type prepareOpts struct {
	IO     cmdio.Options
	DryRun bool
}

func (o *prepareOpts) setup(flags *pflag.FlagSet) {
	flags.BoolVar(&o.DryRun, "dry-run", false, "Validate every pair without writing files")
	bindText(&o.IO, flags, mutationText{})
}

func newPrepareCommand() *cobra.Command {
	o := new(prepareOpts)
	cmd := &cobra.Command{
		Use:   "prepare <path>...",
		Short: "Stamp local browser JavaScript bundles and their maps with matching Debug IDs.",
		Args:  cobra.MinimumNArgs(1),
		Long: `Prepare completed build outputs in place, without uploading or contacting Grafana.
Supply a .js or .mjs bundle, its sibling <bundle>.map, or a directory of such
pairs. Each map must be a separate, regular v3 map. If the bundle has a
sourceMappingURL, it must be a final line comment naming that sibling.
The check also rejects directive-like text inside strings rather than guessing
whether it is executable. Use the existing upsert without preparation for
these bundles. Use --dry-run to check all pairs first. Repeating preparation verifies the
exact inputs and leaves prepared files untouched. Foreign IDs are not replaced.

The runtime footer preserves executable line and column positions. If a
synchronous exception stops the bundle before the footer runs, the SDK cannot
report its ID. The footer needs a browser global reachable through globalThis,
self or window. It cannot register if the bundle shadows all three.
Prepare before computing content hashes, integrity attributes,
signatures or compressed copies. Do not run a build or deploy concurrently:
each file is replaced separately. If interrupted, rebuild from clean inputs.
Upload the prepared artifacts separately with sourcemaps upsert --release.`,
		Example: `  # Preview preparation for a build directory.
  gcx et sourcemaps prepare dist/ --dry-run

  # Stamp an emitted bundle and its sibling map before deployment.
  gcx error-tracking sourcemaps prepare dist/app.js

  # As an agent: verify or prepare several pairs and inspect the file receipt.
  gcx et sourcemaps prepare dist/app.js dist/vendor.mjs -o json`,
		Annotations: map[string]string{
			agent.AnnotationTokenCost: "medium",
			agent.AnnotationLLMHint:   "<bundle.js> --dry-run -o json",
			// Preparation does not inherit the provider's Cloud-only requirement.
			agent.AnnotationAvailability: "",
		},
		RunE: func(cmd *cobra.Command, paths []string) error {
			files, err := o.Validate(cmd, paths)
			if err != nil {
				return err
			}
			return o.run(cmd, files)
		},
	}
	o.setup(cmd.Flags())
	return cmd
}

// Preparation uses the adjacent-pair subset of upsert's pairing rules.
// Refuse duplicate upload names instead of stamping files upsert cannot send.
func preparePaths(paths []string) ([]string, error) {
	names := map[string]string{}
	bundles := map[string]bool{}
	for _, root := range paths {
		if strings.TrimSpace(root) == "" {
			return nil, errors.New("path must not be empty")
		}
		root = filepath.Clean(root)
		found := false
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			bundle := strings.TrimSuffix(path, ".map")
			if isAppleDouble(path) || (!isBundle(bundle) && !strings.HasSuffix(path, ".map")) {
				if path == root {
					return fmt.Errorf("%s: expected a browser bundle, map or directory", path)
				}
				return nil
			}
			if filepath.Ext(bundle) != ".js" && filepath.Ext(bundle) != ".mjs" {
				return fmt.Errorf("%s: only browser .js and .mjs pairs can be prepared", path)
			}
			if !d.Type().IsRegular() {
				return fmt.Errorf("%s: expected a regular file, not a link or device", path)
			}
			abs, err := filepath.Abs(bundle)
			if err != nil {
				return err
			}
			name := filepath.Base(bundle)
			if other := names[name]; other != "" && other != abs {
				return fmt.Errorf("ambiguous bundle name: %s and %s", other, abs)
			}
			names[name] = abs
			bundles[abs] = true
			found = true
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, fmt.Errorf("%s: no browser bundles or maps found", root)
		}
	}
	return slices.Sorted(maps.Keys(bundles)), nil
}

type prepareFile struct {
	path   string
	info   fs.FileInfo
	output []byte
	temp   string
}

func readPrepareFile(path string, total *int64) (prepareFile, []byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return prepareFile{}, nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return prepareFile{}, nil, fmt.Errorf("%s: expected a nonempty regular file, not a link or device", path)
	}
	if info.Size() > maxUploadSize-*total {
		return prepareFile{}, nil, fmt.Errorf("%s: input exceeds the 256 MiB total limit", path)
	}
	*total += info.Size()
	b, err := os.ReadFile(path)
	return prepareFile{path: path, info: info}, b, err
}

func checkReplacement(f prepareFile) error {
	if f.info.Mode().Perm()&0o222 == 0 {
		return &fs.PathError{Op: "prepare read-only file", Path: f.path, Err: fs.ErrPermission}
	}
	for _, suffix := range []string{".gz", ".br"} {
		_, err := os.Lstat(f.path + suffix)
		switch {
		case err == nil:
			return fmt.Errorf("%s%s: prepare before compressing the build", f.path, suffix)
		case !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	return nil
}

// A missing argument or sibling is bad input. A file that exists but cannot
// be accessed must keep its underlying error for the process diagnostic.
func prepareInputError(cmd *cobra.Command, err error) error {
	if _, ok := errors.AsType[*fs.PathError](err); ok && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return usage(cmd, printable(err.Error()))
}

func (o *prepareOpts) Validate(cmd *cobra.Command, paths []string) ([]prepareFile, error) {
	if err := validIO(cmd, &o.IO); err != nil {
		return nil, err
	}
	bundles, err := preparePaths(paths)
	if err != nil {
		return nil, prepareInputError(cmd, err)
	}
	var files []prepareFile
	var total int64
	for _, path := range bundles {
		if err := cmd.Context().Err(); err != nil {
			return nil, err
		}
		bundle, js, err := readPrepareFile(path, &total)
		if err != nil {
			return nil, prepareInputError(cmd, err)
		}
		sourceMap, sm, err := readPrepareFile(path+".map", &total)
		if err != nil {
			return nil, prepareInputError(cmd, err)
		}
		bundle.output, sourceMap.output, err = stampPair(path, js, sm)
		if err != nil {
			return nil, usage(cmd, printable(fmt.Sprintf("%s: %s", path, err)))
		}
		if bundle.output != nil {
			for _, f := range []prepareFile{bundle, sourceMap} {
				if err := checkReplacement(f); err != nil {
					return nil, prepareInputError(cmd, err)
				}
			}
			total += int64(len(bundle.output) - len(js) + len(sourceMap.output) - len(sm))
			if total > maxUploadSize {
				return nil, usage(cmd, "prepared files exceed the 256 MiB upload limit")
			}
		}
		files = append(files, bundle, sourceMap)
	}
	return files, nil
}

// Stage replacements in the original directories, preserving permissions.
// A write failure while staging never truncates or edits an input file.
func (f *prepareFile) stage() error {
	out, err := os.CreateTemp(filepath.Dir(f.path), ".gcx-prepare-*")
	if err != nil {
		return err
	}
	f.temp = out.Name()
	_, err = out.Write(f.output)
	if err == nil {
		err = out.Chmod(f.info.Mode().Perm())
	}
	return errors.Join(err, out.Close())
}

func (f *prepareFile) replace() error {
	now, err := os.Lstat(f.path)
	if err != nil {
		return err
	}
	if !os.SameFile(f.info, now) || now.Mode() != f.info.Mode() || now.Size() != f.info.Size() || !now.ModTime().Equal(f.info.ModTime()) {
		return fmt.Errorf("%s changed during preparation", f.path)
	}
	if err := os.Rename(f.temp, f.path); err != nil {
		return err
	}
	f.temp = ""
	return nil
}

type prepareReceipt struct {
	cmdio.ArtifactReceipt

	DryRun bool `json:"dry_run,omitempty"`
}

func (r prepareReceipt) line() string {
	if r.DryRun {
		return fmt.Sprintf("Validated %d files; no files written.", r.Summary.Succeeded+r.Summary.Skipped)
	}
	if len(r.Failures) > 0 {
		return fmt.Sprintf("Preparation stopped at %s: %s (files written: %d)", r.Failures[0].Target.Name, r.Failures[0].Error, r.Summary.Succeeded)
	}
	return fmt.Sprintf("Prepared %d files; %d unchanged.", r.Summary.Succeeded, r.Summary.Skipped)
}

func (o *prepareOpts) emitReceipt(cmd *cobra.Command, r prepareReceipt) error {
	// Explicit selectors and formats apply to the receipt, not the artifacts.
	for _, flag := range []string{"output", "json", "jq"} {
		if cmd.Flags().Changed(flag) {
			return emit(cmd, &o.IO, r)
		}
	}
	return cmdio.EmitArtifactResult(cmd.OutOrStdout(), r, func(w io.Writer) error { return o.IO.Encode(w, r) })
}

func (o *prepareOpts) run(cmd *cobra.Command, files []prepareFile) error {
	r := prepareReceipt{ArtifactReceipt: cmdio.NewArtifactReceipt("prepared", "JavaScript and source map v3"), DryRun: o.DryRun}
	// Field discovery must never change files.
	if o.IO.JSONDiscovery {
		return emit(cmd, &o.IO, r)
	}
	defer func() {
		for _, f := range files {
			if f.temp != "" {
				_ = os.Remove(f.temp)
			}
		}
	}()
	for i := range files {
		if o.DryRun || files[i].output == nil {
			continue
		}
		if err := cmd.Context().Err(); err != nil {
			return err
		}
		if err := files[i].stage(); err != nil {
			return err
		}
	}
	for i := range files {
		f := &files[i]
		if f.output == nil {
			r.Summary.Skipped++
			continue
		}
		if o.DryRun {
			r.Summary.Succeeded++
			continue
		}
		err := cmd.Context().Err()
		if err == nil {
			err = f.replace()
		}
		if err != nil {
			if r.Summary.Succeeded == 0 {
				return err
			}
			r.Summary.Failed++
			r.Failures = append(r.Failures, cmdio.MutationFailure{Target: cmdio.MutationTarget{Name: f.path}, Error: printable(err.Error()) + "; rebuild from clean inputs before deploying"})
			r.Summary.Skipped += len(files) - i - 1
			if emitErr := o.emitReceipt(cmd, r); emitErr != nil {
				return emitErr
			}
			return gcxerrors.NewEmittedError(gcxerrors.ExitPartialFailure, err)
		}
		r.Files = append(r.Files, cmdio.ArtifactFile{Path: f.path})
		r.Summary.Succeeded++
	}
	return o.emitReceipt(cmd, r)
}
