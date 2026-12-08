package local

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/logs"
	"github.com/grafana/gcx/internal/output"
	"github.com/grafana/gcx/internal/resources"
	"github.com/grafana/gcx/internal/resources/adapter"
	"github.com/grafana/gcx/internal/shared"
	"github.com/grafana/grafana-app-sdk/logging"
	"golang.org/x/sync/errgroup"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

type UnrecognisedFormatError struct {
	File   string
	Format string
}

func (e UnrecognisedFormatError) Error() string {
	if e.Format != "" {
		return "unrecognized format " + e.Format
	}

	return "unrecognized format for " + e.File
}

type ParseError struct {
	File string
	Err  error
}

func (err ParseError) Error() string {
	return fmt.Sprintf("parse error in '%s': %s", err.File, err.Err)
}

type ErrorListener func(err error, path string)

// FSReader is a reader that reads resources from the filesystem.
//
// The reader will read all resources from the filesystem and return them as
// an unstructured list.
type FSReader struct {
	// Decoders to use when decoding resources.
	Decoders map[format.Format]format.Codec
	// Whether to stop reading resources upon encountering an error.
	StopOnError bool
	// MaxConcurrentReads is the maximum number of concurrent file reads.
	// If not set, the default is 1.
	MaxConcurrentReads int
	// Warn receives deprecation and duplicate-identity diagnostics; nil uses logging for duplicates.
	Warn io.Writer

	// errorListeners contains a list of listeners that can be notified on
	// error. Only used when StopOnError is false.
	errorListeners []ErrorListener
}

// Read reads all resources from the filesystem and returns them as an unstructured list.
func (reader *FSReader) Read(
	ctx context.Context, dst *resources.Resources, filters resources.Filters, paths []string,
) error {
	logger := logging.FromContext(ctx).With(slog.String("component", "fs_reader"))

	if len(paths) == 0 {
		logger.Debug("no paths or resources to read")
		return nil
	}

	if reader.MaxConcurrentReads < 1 {
		reader.MaxConcurrentReads = shared.DefaultMaxConcurrency
	}

	// Error group & channel for coordinating the reading and processing of resources.
	gr, ctx := errgroup.WithContext(ctx)

	// Read directories.
	pathCh := make(chan string, reader.MaxConcurrentReads)
	gr.Go(func() error {
		defer close(pathCh)

		for _, path := range paths {
			info, err := os.Stat(path)
			if err != nil {
				if reader.StopOnError {
					return err
				}

				logger.Warn("Failed to stat path", slog.String("path", path), logs.Err(err))
				reader.notifyErrorListeners(err, path)
				continue
			}

			// If the path exists and it's not a directory we don't need to traverse it,
			// and instead we can just send the path for reading.
			if !info.IsDir() {
				select {
				case <-ctx.Done():
					return nil
				case pathCh <- path:
				}

				continue
			}

			if err := filepath.WalkDir(path, func(path string, info os.DirEntry, err error) error {
				// Early return if context is cancelled
				if ctx.Err() != nil {
					return filepath.SkipAll
				}

				if err != nil {
					if reader.StopOnError {
						return err
					}
					logger.Warn("Failed to traverse directory", slog.String("path", path), logs.Err(err))
					reader.notifyErrorListeners(err, path)
					return nil
				}

				// For directories, return nil to continue traversing
				if info.IsDir() {
					return nil
				}

				select {
				case <-ctx.Done():
					return filepath.SkipAll
				case pathCh <- path:
				}

				return nil
			}); err != nil {
				return err
			}
		}

		return nil
	})

	resCh := make(chan readResult, reader.MaxConcurrentReads)
	gr.Go(func() error {
		defer close(resCh)

		readg, ctx := errgroup.WithContext(ctx)
		readg.SetLimit(reader.MaxConcurrentReads)

		for path := range pathCh {
			readg.Go(func() error {
				var object resources.Resource

				// Read and decode the file
				if err := reader.ReadFile(ctx, &object, path); err != nil {
					if reader.StopOnError {
						return fmt.Errorf("failed to read file %s: %w", path, err)
					}

					logger.Warn("failed to read file", slog.String("path", path), logs.Err(err))
					reader.notifyErrorListeners(err, path)
					return nil
				}

				if !filters.Matches(object) {
					logger.Debug("skipping object because it does not match any filters",
						"path", path,
						"gvk", object.GroupVersionKind(),
						"name", object.Name(),
					)
					return nil
				}

				res := readResult{
					Object: object,
					Path:   path,
				}

				select {
				case <-ctx.Done():
				case resCh <- res:
				}

				return nil
			})
		}

		return readg.Wait()
	})

	// Read all results in parallel.
	gr.Go(func() error {
		idx := make(map[resources.ResourceRef]string)
		warned := make(map[schema.GroupVersion]bool)

		for res := range resCh {
			obj := res.Object
			gvk := obj.GroupVersionKind()
			target := resources.NormalizeGVK(gvk)
			if resources.MatchesGroupAlias(target, gvk.Group) {
				// only write on reader.Warn once
				if reader.Warn != nil && !warned[gvk.GroupVersion()] {
					output.EmitWarn(reader.Warn, fmt.Sprintf("apiVersion %q is deprecated; use %q instead", gvk.GroupVersion(), target.GroupVersion()))
					warned[gvk.GroupVersion()] = true
				}

				// but notify for every resource (used by the linter)
				reader.notifyErrorListeners(resources.DeprecatedResourceError{
					Ref:         obj.Ref(),
					Used:        gvk.GroupVersion(),
					Alternative: target.GroupVersion(),
				}, res.Path)
			}

			if adapter.RetainsLocalDuplicates(obj.GroupVersionKind()) {
				dst.AddDistinct(&obj)
				continue
			}

			if previous, ok := idx[obj.Ref()]; ok {
				message := fmt.Sprintf("skipping duplicate object %q: same resource identity as %q; remove stale files before pushing", res.Path, previous)
				if reader.Warn != nil {
					output.EmitWarn(reader.Warn, message)
				} else {
					logger.Warn(message)
				}

				reader.notifyErrorListeners(resources.DuplicatedResourceError{
					Ref:   obj.Ref(),
					Files: []string{idx[obj.Ref()], res.Path},
				}, res.Path)

				continue
			}
			idx[obj.Ref()] = res.Path

			logger.Debug("adding object",
				"gvk", obj.Raw.GetGroupVersionKind(),
				"name", obj.Name(),
				"path", res.Path,
			)

			dst.Add(&obj)
		}

		return nil
	})

	return gr.Wait()
}

// ReadFile reads a resource from a file.
// It expects that the file only contains a single resource. If a YAML file
// contains multiple documents (separated by "---"), only the first is read
// and a warning is logged.
func (reader *FSReader) ReadFile(ctx context.Context, result *resources.Resource, filePath string) error {
	logger := logging.FromContext(ctx).With(slog.String("component", "fs_reader"), slog.String("file", filePath))

	ext := strings.TrimPrefix(path.Ext(filePath), ".")
	decoder, err := reader.decoderForFormat(ext)
	if err != nil {
		return err
	}

	logger.Debug("Parsing file", slog.String("file", filePath), slog.String("codec", string(decoder.Format())))

	data, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}

	// Warn on multi-document YAML — only the first document is processed.
	if (ext == "yaml" || ext == "yml") && hasMultipleYAMLDocuments(data) {
		logger.Warn("File contains multiple YAML documents — only the first will be processed; split into separate files for batch operations",
			slog.String("file", filePath))
	}

	return reader.readRaw(decoder, bytes.NewReader(data), filePath, result)
}

// hasMultipleYAMLDocuments returns true if data contains more than one
// YAML document separator ("---" on its own line).
func hasMultipleYAMLDocuments(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if string(bytes.TrimSpace(line)) == "---" {
			return true
		}
	}
	return false
}

// ReadBytes reads a resource from a byte slice.
func (reader *FSReader) ReadBytes(
	ctx context.Context, dst *resources.Resources, raw []byte, inputFormat string,
) error {
	logger := logging.FromContext(ctx).With(slog.String("component", "fs_reader"))
	logger.Debug("Parsing bytes", slog.String("format", inputFormat))

	decoder, err := reader.decoderForFormat(inputFormat)
	if err != nil {
		return err
	}

	res := &resources.Resource{}
	if err := reader.readRaw(decoder, bytes.NewBuffer(raw), "", res); err != nil {
		return err
	}
	dst.Add(res)

	return nil
}

func (reader *FSReader) readRaw(
	decoder format.Codec, src io.Reader, path string, dst *resources.Resource,
) error {
	object := &unstructured.Unstructured{}

	if err := decoder.Decode(src, object); err != nil {
		return ParseError{Err: err, File: path}
	}

	if err := dst.SetUnstructured(object); err != nil {
		return err
	}

	dst.SetSource(resources.SourceInfo{
		Path:   path,
		Format: decoder.Format(),
	})

	return nil
}

func (reader *FSReader) decoderForFormat(input string) (format.Codec, error) {
	switch input {
	case "json":
		return reader.Decoders[format.JSON], nil
	case "yaml", "yml":
		return withExponentFloats(reader.Decoders[format.YAML]), nil
	default:
		return nil, UnrecognisedFormatError{Format: input}
	}
}

// AddErrorListener registers a new error listener.
func (reader *FSReader) AddErrorListener(listener ErrorListener) {
	reader.errorListeners = append(reader.errorListeners, listener)
}

func (reader *FSReader) notifyErrorListeners(err error, path string) {
	for _, listener := range reader.errorListeners {
		listener(err, path)
	}
}

type readResult struct {
	Object resources.Resource
	Path   string
}

// withExponentFloats returns a copy of a YAML codec that decodes exponent-only
// numbers (1e-07) as floats, as resource manifests expect. Other codecs are
// returned unchanged.
func withExponentFloats(codec format.Codec) format.Codec {
	if yamlCodec, ok := codec.(*format.YAMLCodec); ok {
		clone := *yamlCodec
		clone.PromoteExponentFloats = true

		return &clone
	}

	return codec
}
