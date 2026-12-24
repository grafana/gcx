package output

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/grafana/gcx/internal/agent"
	"github.com/grafana/gcx/internal/format"
	"github.com/grafana/gcx/internal/terminal"
	"github.com/itchyny/gojq"
	"github.com/spf13/pflag"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const (
	jsonDiscoverySentinel     = "?"
	jsonDiscoveryListSentinel = "list"
)

type Options struct {
	OutputFormat  string
	JSONFields    []string
	JSONDiscovery bool

	// IsPiped reports whether stdout is not connected to a terminal.
	// Populated from terminal.IsPiped() during BindFlags.
	IsPiped bool

	// NoTruncate reports whether table column truncation should be suppressed.
	// Populated from terminal.NoTruncate() during BindFlags.
	NoTruncate bool

	// ErrWriter is the writer for hints and diagnostics (defaults to os.Stderr).
	ErrWriter io.Writer

	customCodecs        map[string]format.Codec
	defaultFormat       string
	defaultFormatPinned bool
	hiddenFormats       map[string]bool // formats removed from the advertised menu (see HideFormat)
	artifactFormats     []string        // formats whose codec writes a file, not stdout (see MarkArtifactFormat)
	flags               *pflag.FlagSet
	jsonFieldValidator  func(fields []string) error // optional; invoked before field extraction when --json is used
	jqQuery             *gojq.Query                 // compiled --jq query; nil when flag not set
	jsonFieldsHintShown bool
	listLimit           *int // registered by BindListLimit; Validate enforces >= 0
}

// SetJSONFieldValidator registers an optional validator invoked before field
// extraction when --json is used for field selection. The validator receives
// the list of requested field names. UnknownFieldSelectionError and
// ArrayPathSelectionError become warnings; any other error aborts encoding.
//
// The validator is NOT invoked for --json list (field discovery) — that path
// enumerates available fields and returns them; selection is not performed.
func (opts *Options) SetJSONFieldValidator(validator func(fields []string) error) {
	opts.jsonFieldValidator = validator
}

func (opts *Options) RegisterCustomCodec(name string, codec format.Codec) {
	if opts.customCodecs == nil {
		opts.customCodecs = make(map[string]format.Codec)
	}

	opts.customCodecs[name] = codec
}

func (opts *Options) DefaultFormat(name string) {
	opts.defaultFormat = name
}

// PinDefaultFormat sets the command's default output format and exempts it
// from the agent-mode "agents" default override applied in BindFlags.
//
// File-writing commands (resources pull, resources edit) must use this:
// their OutputFormat doubles as the on-disk file extension and the encoder,
// so silently flipping the default to the agents codec in agent mode would
// write `<name>.agents` files — and, for payloads above the spill threshold,
// write a spill-summary envelope instead of the resource content. An explicit
// -o flag from the user still wins over the pinned default.
//
// A pinned command's -o selects the file or buffer format, not the stdout
// protocol, so BindFlags marks its output flag with PinnedFormatAnnotation.
func (opts *Options) PinDefaultFormat(name string) {
	opts.defaultFormat = name
	opts.defaultFormatPinned = true
}

// HideFormat removes a format name from the advertised format menu — the
// -o usage string built by BindFlags and the "Valid formats are: ..."
// error listings — without unregistering the codec. Resolution is
// unaffected: an explicit -o <name> still reaches the codec, so the
// command's own Validate keeps owning the rejection with a
// context-specific error. Used by commands that reject a built-in display
// codec (resources pull and edit reject `agents`), so the menu never
// advertises a format the command will refuse. Call before BindFlags.
func (opts *Options) HideFormat(name string) {
	if opts.hiddenFormats == nil {
		opts.hiddenFormats = make(map[string]bool)
	}
	opts.hiddenFormats[name] = true
}

// Annotations BindFlags puts on the output flag so code that sees only the
// parsed flag (the root error reporter) can tell whether an explicit -o chose
// the stdout format.
const (
	// FormatFlagAnnotation marks a -o/--output flag bound by BindFlags as an
	// output-format selector. A command that binds its own -o (a destination
	// directory, say) does not carry it.
	FormatFlagAnnotation = "gcx.grafana.com/output-format-flag"

	// PinnedFormatAnnotation marks the output flag of a command whose default
	// format was pinned with PinDefaultFormat. Such commands write their result
	// to disk or an editor buffer and keep stdout for a JSON receipt in agent
	// mode, so an explicit -o there does not choose the stdout format.
	PinnedFormatAnnotation = "gcx.grafana.com/output-format-pinned"

	// ArtifactFormatsAnnotation lists the formats (see MarkArtifactFormat)
	// whose codec writes a file rather than stdout.
	ArtifactFormatsAnnotation = "gcx.grafana.com/output-artifact-formats"
)

// MarkArtifactFormat declares that the named format's codec writes a file and
// leaves stdout to an artifact receipt (see EmitArtifactResult), so selecting
// it with -o does not choose the stdout format. Call it next to the codec's
// RegisterCustomCodec, before BindFlags.
func (opts *Options) MarkArtifactFormat(name string) {
	opts.artifactFormats = append(opts.artifactFormats, name)
}

func (opts *Options) BindFlags(flags *pflag.FlagSet) {
	defaultFormat := "json"
	if opts.defaultFormat != "" {
		defaultFormat = opts.defaultFormat
	}

	// Agent mode: override any per-command default with the agents codec.
	// Explicit -o flag from user still takes precedence (via cobra flag
	// parsing). Commands whose default was pinned via PinDefaultFormat
	// (file-writing commands) are exempt from the override.
	if agent.IsAgentMode() && !opts.defaultFormatPinned {
		defaultFormat = string(agentsFormat)
	}

	// Populate pipe/truncation state from package-level terminal detection.
	// These are set by root PersistentPreRun via terminal.Detect() and
	// terminal.SetNoTruncate(). Codecs may also read terminal state directly.
	opts.IsPiped = terminal.IsPiped()
	opts.NoTruncate = terminal.NoTruncate()

	flags.StringVarP(&opts.OutputFormat, "output", "o", defaultFormat, "Output format. One of: "+strings.Join(opts.allowedCodecs(), ", "))
	_ = flags.SetAnnotation("output", FormatFlagAnnotation, []string{"true"})
	if opts.defaultFormatPinned {
		_ = flags.SetAnnotation("output", PinnedFormatAnnotation, []string{"true"})
	}
	if len(opts.artifactFormats) > 0 {
		_ = flags.SetAnnotation("output", ArtifactFormatsAnnotation, opts.artifactFormats)
	}
	flags.String("json", "", "Comma-separated list of dotted field paths to include in JSON output (e.g. spec.name), or 'list' (or '?') to discover the available paths")
	flags.String("jq", "", "jq expression to apply to JSON output. Mutually exclusive with --json.")

	opts.flags = flags
}

func (opts *Options) Validate() error {
	codec := opts.codecFor(opts.OutputFormat)
	if codec == nil {
		return fmt.Errorf("unknown output format '%s'. Valid formats are: %s", opts.OutputFormat, strings.Join(opts.allowedCodecs(), ", "))
	}

	if opts.listLimit != nil && *opts.listLimit < 0 {
		return fmt.Errorf("invalid --limit %d: must be >= 0 (0 means all results are returned)", *opts.listLimit)
	}

	if err := opts.applyJSONFlag(); err != nil {
		return err
	}
	return opts.applyJQFlag()
}

// applyJSONFlag processes the --json flag value. When -o/--output is explicitly
// set to a non-JSON format, it returns an error because field selection only
// works with JSON output. Combining -o json with --json is allowed since
// there is no conflict. The agents format is intentionally excluded — in agent
// mode the implicit default is agents, and users should pass only --json
// (without an explicit -o) to combine field selection with the agents codec.
func (opts *Options) applyJSONFlag() error {
	if opts.flags == nil {
		return nil
	}

	jsonFlag := opts.flags.Lookup("json")
	if jsonFlag == nil || !jsonFlag.Changed {
		return nil
	}

	// Only reject when -o is explicitly set to a non-JSON format.
	// -o json (or omitted) is fine — --json implies JSON anyway.
	outputFlag := opts.flags.Lookup("output")
	if outputFlag != nil && outputFlag.Changed &&
		outputFlag.Value.String() != "json" {
		return fmt.Errorf("--json requires JSON output, but -o %s was specified", outputFlag.Value.String())
	}

	jsonValue := jsonFlag.Value.String()
	if jsonValue == jsonDiscoverySentinel || jsonValue == jsonDiscoveryListSentinel {
		opts.JSONDiscovery = true
		opts.OutputFormat = "json" // force JSON so Encode routes to encodeDiscovery for table-default commands
		return nil
	}

	fields := strings.Split(jsonValue, ",")
	nonEmpty := fields[:0]
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" {
			nonEmpty = append(nonEmpty, f)
		}
	}
	opts.JSONFields = nonEmpty
	opts.OutputFormat = "json"

	return nil
}

// applyJQFlag validates --jq and its output format, rejecting --json.
// Bare --jq selects JSON even in agent mode; explicit -o agents keeps spilling.
func (opts *Options) applyJQFlag() error {
	if opts.flags == nil {
		return nil
	}

	jqFlag := opts.flags.Lookup("jq")
	if jqFlag == nil || !jqFlag.Changed {
		return nil
	}

	jsonFlag := opts.flags.Lookup("json")
	if jsonFlag != nil && jsonFlag.Changed {
		return errors.New("--jq and --json cannot be used together; use jq selectors instead of --json field selection")
	}

	outputFlag := opts.flags.Lookup("output")
	if outputFlag != nil && outputFlag.Changed {
		switch outputFlag.Value.String() {
		case "json", "agents":
		default:
			return fmt.Errorf("--jq requires JSON output (json or agents), but -o %s was specified", outputFlag.Value.String())
		}
	}

	query, err := gojq.Parse(jqFlag.Value.String())
	if err != nil {
		return fmt.Errorf("invalid --jq expression: %w", err)
	}

	opts.jqQuery = query
	if outputFlag == nil || !outputFlag.Changed {
		opts.OutputFormat = "json"
	}
	return nil
}

// JQActive reports whether jq is active. Callers must not bypass Options.Encode
// with a fused envelope that would drop the transformation.
func (opts *Options) JQActive() bool {
	return opts.jqQuery != nil
}

// Codec returns the codec for the configured output format.
// We have to return an interface here.
func (opts *Options) Codec() (format.Codec, error) { //nolint:ireturn
	codec := opts.codecFor(opts.OutputFormat)
	if codec == nil {
		return nil, fmt.Errorf(
			"unknown output format '%s'. Valid formats are: %s", opts.OutputFormat, strings.Join(opts.allowedCodecs(), ", "),
		)
	}

	return codec, nil
}

// IsJSONFormat reports whether a format carries JSON results and in-band errors.
func IsJSONFormat(name string) bool {
	return name == string(format.JSON) || name == string(agentsFormat)
}

func (opts *Options) Encode(dst io.Writer, value any) error {
	codec, err := opts.Codec()
	if err != nil {
		return err
	}

	// Suppress low-value hints for small or already-selected results.
	// Pinned file-output commands reject --json and --jq, so they get no hint.
	isJSONLike := IsJSONFormat(string(codec.Format()))
	offerHint := !opts.jsonFieldsHintShown && agent.IsAgentMode() &&
		!opts.JSONDiscovery && len(opts.JSONFields) == 0 && opts.jqQuery == nil && !opts.defaultFormatPinned

	if !isJSONLike {
		return codec.Encode(dst, value)
	}
	if !offerHint {
		return opts.encodeJSONLike(dst, codec, value)
	}

	// A spill receipt carries the hint in its "hint" field. Other output gets
	// the hint on stderr after the payload, and only when the payload is large.
	agents, isAgents := codec.(*agentsCodec)
	if isAgents {
		agents.receiptHint = fieldsHintSummary
	}
	counter := &countingWriter{w: dst}
	if err := codec.Encode(counter, value); err != nil {
		return err
	}
	if isAgents && agents.spilled {
		opts.jsonFieldsHintShown = true
		return nil
	}
	if counter.n >= fieldsHintMinBytes {
		opts.jsonFieldsHintShown = true
		w := opts.ErrWriter
		if w == nil {
			w = os.Stderr
		}
		emitHint(w, fieldsHintSummary, "")
	}
	return nil
}

// fieldsHintSummary is the text of the agent-mode field-selection hint.
const fieldsHintSummary = "use --json list to discover the dotted paths, then --json <path>,<path> for field selection, or --jq '<expr>' for transformation (group_by, filter, count) — no external parsing needed"

// fieldsHintMinBytes is the encoded payload size at which gcx shows the
// field-selection hint. A smaller payload costs few tokens, so the hint
// gives no value there.
const fieldsHintMinBytes = 8 * 1024

// countingWriter counts the bytes that pass through to w.
type countingWriter struct {
	w io.Writer
	n int
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += n
	return n, err
}

// encodeJSONLike applies --jq, --json list, and --json field selection before
// it encodes value with a JSON-like codec.
func (opts *Options) encodeJSONLike(dst io.Writer, codec format.Codec, value any) error {
	if opts.jqQuery != nil {
		jq := NewJQCodec(opts.jqQuery)
		if agents, ok := codec.(*agentsCodec); ok {
			return agents.encodeJQ(dst, jq.results(value))
		}
		return jq.Encode(dst, value)
	}
	if opts.JSONDiscovery {
		return opts.encodeDiscovery(dst, value)
	}
	if len(opts.JSONFields) > 0 {
		fieldCodec := NewFieldSelectCodecWithValidator(opts.JSONFields, opts.jsonFieldValidator)
		warningWriter := opts.ErrWriter
		if warningWriter == nil {
			warningWriter = os.Stderr
		}
		fieldCodec.SetWarningWriter(warningWriter)
		return fieldCodec.Encode(dst, value)
	}

	return codec.Encode(dst, value)
}

// encodeDiscovery marshals value to discover its available field names, prints
// them one per line, and returns without encoding the full value.
func (opts *Options) encodeDiscovery(dst io.Writer, value any) error {
	obj, err := marshalToSampleMap(value)
	if err != nil {
		return fmt.Errorf("field discovery: %w", err)
	}
	for _, field := range DiscoverFields(obj) {
		fmt.Fprintln(dst, field)
	}
	return nil
}

// marshalToSampleMap converts an arbitrary value into a single map[string]any
// suitable for field discovery. For slices/arrays it returns the first element.
// Handles unstructured.Unstructured and unstructured.UnstructuredList directly
// because their value-type MarshalJSON may not be available (pointer receiver).
func marshalToSampleMap(value any) (map[string]any, error) {
	// Handle k8s unstructured types directly — avoids MarshalJSON pointer
	// receiver issues and is more efficient than marshal/unmarshal.
	switch v := value.(type) {
	case unstructured.Unstructured:
		return v.Object, nil
	case *unstructured.Unstructured:
		return v.Object, nil
	case unstructured.UnstructuredList:
		if len(v.Items) > 0 {
			return v.Items[0].Object, nil
		}
		return nil, errors.New("cannot discover fields from empty UnstructuredList")
	case *unstructured.UnstructuredList:
		if len(v.Items) > 0 {
			return v.Items[0].Object, nil
		}
		return nil, errors.New("cannot discover fields from empty UnstructuredList")
	case map[string]any:
		// A dynamic map carrying the reserved list_meta key is a list
		// envelope: sample item fields exactly like the marshalled-struct
		// path, so list_meta.* paths are never listed. The map may hold
		// native Go values (a *ListMeta, typed item slices), so sampling
		// runs on a JSON-normalized copy, with the reserved shape validated
		// after normalization. All other maps stay as-is — raw passthrough
		// payloads (e.g. gcx api responses) keep discovering their own
		// fields.
		if _, ok := v[ListMetaKey]; ok {
			if m, err := toMap(v); err == nil && hasListMetaEntry(m) {
				return sampleFromObject(m, value), nil
			}
		}
		return v, nil
	}

	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}

	// Try as object first.
	var m map[string]any
	if err := json.Unmarshal(data, &m); err == nil {
		return sampleFromObject(m, value), nil
	}

	// Try as array — use first element.
	var arr []map[string]any
	if err := json.Unmarshal(data, &arr); err == nil {
		if len(arr) > 0 {
			return arr[0], nil
		}
		// Empty array: fall through to reflection-based field enumeration below.
	}

	// Reflection fallback: enumerate exported struct fields from the Go type.
	// Handles empty typed slices where there is no data to sample.
	if fields := reflectFieldPaths(reflect.TypeOf(value)); len(fields) > 0 {
		return nullFieldMap(fields), nil
	}

	return nil, fmt.Errorf("cannot discover fields from %T: not a JSON object or array", value)
}

// reflectFields enumerates the JSON field names of a Go struct type using
// reflection. Handles slices and pointers by unwrapping to the element type.
// Returns nil if the type is not a struct after unwrapping.
// Fields tagged json:"-" are excluded. Fields with no json tag use the
// struct field name. The fields of an embedded struct are promoted into the
// parent, exactly as encoding/json writes them, so discovery lists only names
// that field selection accepts.
func reflectFields(t reflect.Type) []string {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return jsonFieldNames(t, embeddedDepth)
}

// reflectFieldPaths returns all field paths that --json can select. It is
// used when an empty typed result has no object from which to discover paths.
func reflectFieldPaths(t reflect.Type) []string {
	t = unwrapType(t)
	if implementsJSONMarshaler(t) {
		return nil
	}
	return typePaths(t, "", typePathDepth)
}

// sampleFromObject picks the representative sample map for field discovery
// from a marshaled object: the first element of an "items" array or of a
// single-key list envelope (e.g. {"datasources": [...]}), reflected item
// fields for an envelope with no rows, or the object itself.
//
// The reserved ListMetaKey ("list_meta") truncation-metadata sibling is
// transparent to discovery: envelopes are recognized with or without it, the
// sample is always an item, and list_meta.* paths are never listed.
func sampleFromObject(m map[string]any, value any) map[string]any {
	// Explicitly-marked list envelope: sample the first item under the
	// declared key, or reflect on that key's slice field when there are no
	// rows, so discovery lists item-level fields either way.
	if env, ok := value.(ListEnvelope); ok {
		if items := toSliceOfMaps(m[env.ListItemsKey()]); len(items) > 0 {
			return items[0]
		}
		if fields := reflectSliceFieldByKey(reflect.TypeOf(value), env.ListItemsKey()); len(fields) > 0 {
			return nullFieldMap(fields)
		}
		// A gcx.list page with no rows and an item type that can't be
		// reflected has no item fields to discover. Sampling the envelope
		// would list type, schema_version and metadata.*.
		if IsListPage(value) {
			return map[string]any{}
		}
	}
	// If the object has an "items" array, use the first element.
	if raw, ok := m["items"]; ok {
		if items := toSliceOfMaps(raw); len(items) > 0 {
			return items[0]
		}
	}
	// Single-key list envelope (optionally with a list_meta sibling): sample
	// the first item so discovery lists item-level fields.
	if _, items, ok := singleKeyItems(m); ok && len(items) > 0 {
		return items[0]
	}
	// Single-key envelope with no rows (empty or nil slice): reflect on the
	// wrapper struct's sole slice field so discovery still works.
	if nonListMetaKeyCount(m) == 1 {
		if fields := reflectSingleSliceField(reflect.TypeOf(value)); len(fields) > 0 {
			return nullFieldMap(fields)
		}
	}
	// Not an envelope shape (or an empty dynamic envelope with no element
	// type to reflect on): sample the object itself, minus the reserved
	// truncation-metadata entry — list_meta.* paths are never discoverable.
	return withoutListMetaEntry(m)
}

// withoutListMetaEntry returns m without its reserved truncation-metadata
// entry (see isListMetaEntry). Returns m unchanged when no reserved entry is
// present.
func withoutListMetaEntry(m map[string]any) map[string]any {
	if !hasListMetaEntry(m) {
		return m
	}
	out := make(map[string]any, len(m)-1)
	for k, v := range m {
		if isListMetaEntry(k, v) {
			continue
		}
		out[k] = v
	}
	return out
}

// nullFieldMap builds a discovery sample map whose keys are the given field
// names, each mapped to nil. Used when there is no data row to sample and the
// field set has to come from reflection instead.
func nullFieldMap(fields []string) map[string]any {
	result := make(map[string]any, len(fields))
	for _, f := range fields {
		result[f] = nil
	}
	return result
}

// reflectSingleSliceField returns the JSON field names of the element type of
// a struct's sole exported field, which must be a slice of structs. Returns
// nil unless t (after pointer unwrapping) is a struct with exactly one
// exported non-json:"-" field of slice kind. Used to discover item fields of
// an empty single-key list envelope. A field carrying the reserved
// ListMetaKey json tag (truncation metadata) does not count against the
// single-field shape.
func reflectSingleSliceField(t reflect.Type) []string {
	if t == nil {
		return nil
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	var sliceType reflect.Type
	exported := 0
	for f := range t.Fields() {
		if !f.IsExported() || f.Tag.Get("json") == "-" {
			continue
		}
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name == ListMetaKey {
			continue
		}
		exported++
		if f.Type.Kind() == reflect.Slice {
			sliceType = f.Type
		}
	}
	if exported != 1 || sliceType == nil {
		return nil
	}
	return reflectFieldPaths(sliceType)
}

// reflectSliceFieldByKey returns the JSON field names of the element type of
// the struct field whose JSON name matches key and whose kind is slice.
// Used to discover item fields of an empty ListEnvelope. Returns nil when t
// (after pointer unwrapping) is not a struct or has no matching slice field.
func reflectSliceFieldByKey(t reflect.Type, key string) []string {
	return reflectFieldPaths(sliceElemTypeByKey(t, key))
}

// We have to return an interface here.
func (opts *Options) codecFor(name string) format.Codec { //nolint:ireturn
	if opts.customCodecs != nil && opts.customCodecs[name] != nil {
		return opts.customCodecs[name]
	}

	if build := builtinCodecs[name]; build != nil {
		return build(opts)
	}
	return nil
}

// builtinCodecs maps each format codecFor builds without a custom codec to
// its constructor, so allowedCodecs can list the names without constructing a
// codec for every command.
var builtinCodecs = map[string]func(*Options) format.Codec{ //nolint:gochecknoglobals // Read-only table of constructors.
	"yaml":               func(*Options) format.Codec { return format.NewYAMLCodec() },
	"json":               func(*Options) format.Codec { return format.NewJSONCodec() },
	string(agentsFormat): func(opts *Options) format.Codec { return newAgentsCodec(opts.ErrWriter) },
}

func (opts *Options) allowedCodecs() []string {
	// Merge builtins and custom codecs into a set so that custom codecs
	// that shadow a builtin name (e.g. a custom "json" codec) are not listed twice.
	all := make(map[string]struct{})
	for name := range builtinCodecs {
		all[name] = struct{}{}
	}
	for name := range opts.customCodecs {
		all[name] = struct{}{}
	}

	// Drop menu-hidden formats (see HideFormat). Custom codecs registered
	// under a hidden name stay hidden too — the command asked for the name
	// to disappear from the menu, whatever backs it.
	for name := range opts.hiddenFormats {
		delete(all, name)
	}

	allowedCodecs := slices.Collect(maps.Keys(all))
	sort.Strings(allowedCodecs)

	return allowedCodecs
}

// EmitHint writes a hint diagnostic to w. In agent mode the record is JSONL
// with class:"hint" to match the FR-104 typed-class schema used by provider
// commands. In TTY mode the line is "hint: <summary>" (with ": <command>"
// appended when command is non-empty). command may be empty.
func EmitHint(w io.Writer, summary, command string) {
	if agent.IsAgentMode() {
		type hintEvent struct {
			Class   string `json:"class"`
			Summary string `json:"summary"`
			Command string `json:"command,omitempty"`
		}
		b, _ := json.Marshal(hintEvent{Class: "hint", Summary: summary, Command: command}) //nolint:errchkjson
		fmt.Fprintln(w, string(b))
		return
	}
	if command != "" {
		fmt.Fprintf(w, "hint: %s: %s\n", summary, command)
		return
	}
	fmt.Fprintf(w, "hint: %s\n", summary)
}

// emitHint is the package-private call-through to EmitHint for backward
// compatibility with callers within this package.
func emitHint(w io.Writer, summary, command string) {
	EmitHint(w, summary, command)
}

// EmitWarn writes a warn-class diagnostic to w. In agent mode the record is
// JSONL with class:"warning" to match the FR-104 typed-class schema used by
// provider commands. In TTY mode the line is "warn: <summary>".
func EmitWarn(w io.Writer, summary string) {
	if agent.IsAgentMode() {
		type warnEvent struct {
			Class   string `json:"class"`
			Summary string `json:"summary"`
		}
		b, _ := json.Marshal(warnEvent{Class: "warning", Summary: summary}) //nolint:errchkjson
		fmt.Fprintln(w, string(b))
		return
	}
	fmt.Fprintf(w, "warn: %s\n", summary)
}

// EmitNote writes a note-class diagnostic to w. In agent mode the record is
// JSONL with class:"note" to match the FR-104 typed-class schema used by
// provider commands. In TTY mode the line is "note: <summary>".
func EmitNote(w io.Writer, summary string) {
	if agent.IsAgentMode() {
		type noteEvent struct {
			Class   string `json:"class"`
			Summary string `json:"summary"`
		}
		b, _ := json.Marshal(noteEvent{Class: "note", Summary: summary}) //nolint:errchkjson
		fmt.Fprintln(w, string(b))
		return
	}
	fmt.Fprintf(w, "note: %s\n", summary)
}
