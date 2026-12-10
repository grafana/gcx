package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"iter"
	"maps"
	"strings"

	"github.com/grafana/gcx/internal/format"
	"github.com/itchyny/gojq"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	jqShapeMaxFields     = 20 // cap on field paths carried in JQRuntimeError
	jqShapeMaxFieldDepth = 3  // max dot-separated segments per carried path
)

// JQRuntimeError is returned by JQCodec.Encode when the compiled --jq
// expression fails against the actual output value. It carries a compact
// description of the input shape so the expression can be corrected in one
// retry instead of blind trial and error.
type JQRuntimeError struct {
	Err        error    // underlying gojq evaluation error
	Shape      string   // e.g. "an array of 25 objects"
	Fields     []string // capped, sorted dot-notation paths of a sample object/element
	MoreFields int      // discovered paths beyond the cap
	ArrayInput bool     // input is an array or an object with an items[] array
}

func (e JQRuntimeError) Error() string {
	return fmt.Sprintf("jq runtime: %v", e.Err)
}

func (e JQRuntimeError) Unwrap() error {
	return e.Err
}

// newJQRuntimeError builds a JQRuntimeError from the already-normalized jq
// input (the output of toJQInput): the top-level shape plus field paths from
// a representative object, filtered to shallow paths and capped so the error
// stays compact regardless of input size.
func newJQRuntimeError(evalErr error, input any) JQRuntimeError {
	jqErr := JQRuntimeError{Err: evalErr}

	var sample map[string]any
	switch v := input.(type) {
	case nil:
		jqErr.Shape = "null"
	case string:
		jqErr.Shape = "a string"
	case bool:
		jqErr.Shape = "a boolean"
	case []any:
		jqErr.ArrayInput = true
		if first, ok := firstObject(v); ok {
			jqErr.Shape = fmt.Sprintf("an array of %d objects", len(v))
			sample = first
		} else {
			jqErr.Shape = fmt.Sprintf("an array of %d elements", len(v))
		}
	case map[string]any:
		items, _ := v["items"].([]any)
		if first, ok := firstObject(items); ok {
			jqErr.ArrayInput = true
			jqErr.Shape = fmt.Sprintf(`an object with an "items" array of %d objects`, len(items))
			sample = first
		} else {
			jqErr.Shape = "an object"
			sample = v
		}
	default:
		// toJQInput normalizes everything else to JSON numbers.
		jqErr.Shape = "a number"
	}

	if sample != nil {
		jqErr.Fields, jqErr.MoreFields = shallowFieldPaths(sample)
	}
	return jqErr
}

// firstObject returns the first element of vals as an object map, when the
// slice is non-empty and its first element is one.
func firstObject(vals []any) (map[string]any, bool) {
	if len(vals) == 0 {
		return nil, false
	}
	m, ok := vals[0].(map[string]any)
	return m, ok
}

// shallowFieldPaths discovers dot-notation field paths on sample, keeps only
// paths shallower than jqShapeMaxFieldDepth segments (deep k8s metadata noise
// would drown the useful ones), and caps the result at jqShapeMaxFields.
func shallowFieldPaths(sample map[string]any) ([]string, int) {
	var shallow []string
	for _, p := range DiscoverFields(sample) {
		if strings.Count(p, ".") < jqShapeMaxFieldDepth {
			shallow = append(shallow, p)
		}
	}
	if len(shallow) > jqShapeMaxFields {
		return shallow[:jqShapeMaxFields], len(shallow) - jqShapeMaxFields
	}
	return shallow, 0
}

// JQCodec emits sequential pretty-printed JSON values for bare --jq and -o json.
// Options.Encode routes the same results through agents when explicitly selected.
type JQCodec struct {
	query   *gojq.Query
	decoder *format.JSONCodec
}

// NewJQCodec accepts a query parsed with gojq.Parse during flag validation.
func NewJQCodec(query *gojq.Query) *JQCodec {
	return &JQCodec{query: query, decoder: format.NewJSONCodec()}
}

func (c *JQCodec) Format() format.Format {
	return format.JSON
}

func (c *JQCodec) Encode(dst io.Writer, value any) error {
	encoder := json.NewEncoder(dst)
	encoder.SetIndent("", "  ")

	for v, err := range c.results(value) {
		if err != nil {
			return err
		}
		if err := encoder.Encode(v); err != nil {
			return err
		}
	}
	return nil
}

// results shares input normalization and runtime errors between JSON and agents.
func (c *JQCodec) results(value any) iter.Seq2[any, error] {
	return func(yield func(any, error) bool) {
		input, err := toJQInput(value)
		if err != nil {
			yield(nil, err)
			return
		}
		results := c.query.Run(input)
		for {
			v, ok := results.Next()
			if !ok {
				return
			}
			if err, ok := v.(error); ok {
				yield(nil, newJQRuntimeError(err, input))
				return
			}
			if !yield(v, nil) {
				return
			}
		}
	}
}

func (c *JQCodec) Decode(src io.Reader, value any) error {
	return c.decoder.Decode(src, value)
}

// toJQInput normalizes Go values for gojq without losing integer precision.
// Unwrapping unstructured types avoids pointer-receiver MarshalJSON quirks.
func toJQInput(value any) (any, error) {
	switch v := value.(type) {
	case unstructured.Unstructured:
		value = v.Object
	case *unstructured.Unstructured:
		if v != nil {
			value = v.Object
		}
	case unstructured.UnstructuredList:
		value = unstructuredListAsMap(v)
	case *unstructured.UnstructuredList:
		if v != nil {
			value = unstructuredListAsMap(*v)
		}
	}

	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("jq: marshal input: %w", err)
	}
	var parsed any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&parsed); err != nil {
		return nil, fmt.Errorf("jq: parse input: %w", err)
	}
	return parsed, nil
}

// unstructuredListAsMap keeps list-level fields (metadata.continue, etc.) and
// overlays the normalized items; Items is authoritative over Object["items"].
func unstructuredListAsMap(list unstructured.UnstructuredList) map[string]any {
	out := make(map[string]any, len(list.Object)+1)
	maps.Copy(out, list.Object)
	items := make([]any, len(list.Items))
	for i, item := range list.Items {
		items[i] = item.Object
	}
	out["items"] = items
	return out
}
