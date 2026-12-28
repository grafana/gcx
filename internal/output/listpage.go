package output

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"

	"github.com/spf13/pflag"
)

const (
	// ListType is the `type` discriminator of the list envelope.
	ListType = "gcx.list"
	// ListSchemaVersion is the `schema_version` of the list envelope shape.
	// Adding a key to metadata stays within version "1".
	ListSchemaVersion = "1"
)

// ListPage is the gcx.list envelope that a list command writes for the json,
// yaml and agents formats:
//
//	{"type":"gcx.list","schema_version":"1","metadata":{...},"items":[...]}
//
// Build one with [NewListPage] and write it with [EncodeList]. Items is never
// nil on a page built by NewListPage, so it always encodes as an array.
//
// ListPage implements [ListEnvelope], so --json field selection, discovery and
// agent spill find the items without a new recognition rule. Field selection
// keeps type, schema_version and metadata untouched.
type ListPage[T any] struct {
	Type          string       `json:"type" yaml:"type"`
	SchemaVersion string       `json:"schema_version" yaml:"schema_version"`
	Metadata      ListMetadata `json:"metadata" yaml:"metadata"`
	Items         []T          `json:"items" yaml:"items"`
}

// ListItemsKey marks Items as the item array for field selection, discovery and spill.
func (ListPage[T]) ListItemsKey() string { return "items" }

// isListPage marks every ListPage instantiation so other packages can detect a
// page without knowing its item type; see [IsListPage].
func (ListPage[T]) isListPage() {}

type listPage interface{ isListPage() }

// IsListPage reports whether v is a [ListPage] of any item type. Command
// codecs that wrap the shared json/yaml codecs use it to keep the envelope's
// key order.
func IsListPage(v any) bool {
	_, ok := v.(listPage)
	return ok
}

// ListMetadata is the state of a list page. Every key is always present;
// null means unknown or not applicable, never a sentinel value.
type ListMetadata struct {
	// Truncated is true when items matching the request were left out.
	Truncated bool        `json:"truncated" yaml:"truncated"`
	Limits    ListLimits  `json:"limits" yaml:"limits"`
	Counts    ListCounts  `json:"counts" yaml:"counts"`
	Filters   ListFilters `json:"filters" yaml:"filters"`
	// Next is a runnable command that retrieves more, or nil.
	Next *string `json:"next" yaml:"next"`
	// Warnings carries diagnostics about the result, such as a backend that
	// reported a partial answer. Always present; [] when there are none.
	Warnings []string `json:"warnings" yaml:"warnings"`
	// Context carries request data the command echoes back (for example a
	// positional argument or the resolved time window). Always present; {}
	// when there is none.
	Context map[string]any `json:"context" yaml:"context"`
}

// ListLimits describes what bounded the fetch.
type ListLimits struct {
	// Requested is the effective --limit, or nil when the fetch was unbounded.
	Requested *int `json:"requested" yaml:"requested"`
	// HardCap is a gcx safety cap, set only when that cap, not --limit, was the bound.
	HardCap *int `json:"hardcap" yaml:"hardcap"`
}

// ListCounts describes the size of the page and of the set it came from.
type ListCounts struct {
	// Returned is the number of units in this page. The command states the
	// unit in its help; it is not always len(items).
	Returned int `json:"returned" yaml:"returned"`
	// Total is the size of the complete set after the command's filters, set
	// only when the command observed it. Never estimated.
	Total *int `json:"total" yaml:"total"`
}

// ListFilters describes how the list can be and was narrowed.
type ListFilters struct {
	// Applied holds the effective filters keyed by flag name with dashes. {} when none.
	Applied map[string]any `json:"applied" yaml:"applied"`
	// Available lists the flags that narrow this list, with dashes. [] when none.
	Available []string `json:"available" yaml:"available"`
}

// NamedItem wraps a scalar list value so every item is an object.
type NamedItem struct {
	Name string `json:"name" yaml:"name"`
}

// ListResult is the already-decided state of a fetched page. Only the
// constructors below create one, so it can't describe an inconsistent page
// (a complete page with a total that differs from its size, say).
type ListResult struct {
	truncated bool
	returned  int
	total     *int
	requested *int
	hardcap   *int
	noNext    bool // TruncatedList: no limit flag can retrieve more
}

// Truncated reports whether items were left out.
func (r ListResult) Truncated() bool { return r.truncated }

// Returned is the number of units in the page.
func (r ListResult) Returned() int { return r.returned }

// Total is the observed size of the complete set, or nil when unknown.
func (r ListResult) Total() *int { return copyInt(r.total) }

// Cap is the safety cap that bounded the fetch, or nil when --limit was the bound.
func (r ListResult) Cap() *int { return copyInt(r.hardcap) }

// Requested is the effective limit, or nil when the fetch was unbounded.
func (r ListResult) Requested() *int { return copyInt(r.requested) }

// WithTotal records an observed total for the full set. A complete page keeps
// total == returned. On a truncated page the total must exceed the returned
// count, since something was left out; any other value is inconsistent and is
// dropped, leaving the total unknown, because a total is observed and never
// guessed.
func (r ListResult) WithTotal(n int) ListResult {
	if !r.truncated {
		return r
	}
	if n <= r.returned {
		r.total = nil
		return r
	}
	r.total = &n
	return r
}

// WithRequested records the effective --limit the caller asked for on a
// [TruncatedList] page, whose bound was something else (a server that cut the
// page short). effectiveLimit <= 0 means unbounded and leaves requested null.
// The other constructors take the limit themselves, so on any other page this
// is a no-op and cannot make the result inconsistent.
func (r ListResult) WithRequested(effectiveLimit int) ListResult {
	if !r.noNext {
		return r
	}
	r.requested = limitPtr(effectiveLimit)
	return r
}

// CompleteList applies a client-side limit to a fully fetched list. When items
// are dropped the page is truncated and the total is the observed size.
// effectiveLimit <= 0 means unbounded.
func CompleteList[T any](items []T, effectiveLimit int) ([]T, ListResult) {
	r := ListResult{requested: limitPtr(effectiveLimit)}
	if effectiveLimit <= 0 || len(items) <= effectiveLimit {
		r.returned = len(items)
		r.total = new(len(items))
		return items, r
	}
	total := len(items)
	r.truncated = true
	r.returned = effectiveLimit
	r.total = &total
	return items[:effectiveLimit], r
}

// OverFetchedList applies a limit to items over-fetched by one from a
// paginated source: a spare item proves more data exists, and the total stays
// unknown. effectiveLimit <= 0 means unbounded.
func OverFetchedList[T any](items []T, effectiveLimit int) ([]T, ListResult) {
	r := ListResult{requested: limitPtr(effectiveLimit)}
	if effectiveLimit <= 0 || len(items) <= effectiveLimit {
		r.returned = len(items)
		r.total = new(len(items))
		return items, r
	}
	r.truncated = true
	r.returned = effectiveLimit
	return items[:effectiveLimit], r
}

// PagedList describes a page from a source whose API reports whether more
// pages exist. safetyCap is 0 when the caller has none; it is recorded only
// when it, not the limit, was the bound (limit <= 0 or limit >= safetyCap).
// The total stays unknown on a truncated page.
func PagedList(returned, effectiveLimit int, serverHasMore bool, safetyCap int) ListResult {
	r := ListResult{returned: returned, requested: limitPtr(effectiveLimit)}
	if !serverHasMore {
		r.total = new(returned)
		return r
	}
	r.truncated = true
	if safetyCap > 0 && (effectiveLimit <= 0 || effectiveLimit >= safetyCap) {
		r.hardcap = new(safetyCap)
	}
	return r
}

// TruncatedList describes a page cut with no limit flag and no continuation,
// for example a fixed backend cap. hardCap is optional; never pass a made-up value.
func TruncatedList(returned int, hardCap *int) ListResult {
	return ListResult{truncated: true, returned: returned, hardcap: copyInt(hardCap), noNext: true}
}

// ListOptions configures [NewListPage] and [NewListMetadata].
type ListOptions struct {
	// FilterFlags names the flags that narrow the list, without dashes. Each
	// must exist on the FlagSet or the constructor panics (programmer error).
	// Sort, order and scope flags are not filters.
	FilterFlags []string
	// Applied adds or overrides entries in filters.applied: effective
	// defaults and positional arguments. Keys are spelled by the caller, with
	// dashes for flags.
	Applied map[string]any
	// Argv is the invocation next is derived from. Defaults to os.Args.
	Argv []string
	// Next overrides the generic continuation. It is called only for a
	// truncated page; a nil result means no continuation. The override is the
	// caller's deliberate choice and applies even to a hardcap or
	// [TruncatedList] page, where the generic rule gives no next (k6's
	// max-limit continuation is the case). The stderr hint then names it too.
	Next func(ListResult) *string
	// Warnings becomes metadata.warnings.
	Warnings []string
	// Context becomes metadata.context.
	Context map[string]any
	// Hint overrides the generic stderr hint wording for a truncated page. The
	// text is the hint summary; metadata.next is appended as its command.
	Hint func(ListMetadata) (string, bool)
}

// NewListPage builds the envelope for items. counts.returned comes from r and
// never from len(items). A nil items slice becomes [].
func NewListPage[T any](items []T, r ListResult, flags *pflag.FlagSet, opt ListOptions) ListPage[T] {
	if items == nil {
		items = []T{}
	}
	return ListPage[T]{
		Type:          ListType,
		SchemaVersion: ListSchemaVersion,
		Metadata:      NewListMetadata(r, flags, opt),
		Items:         items,
	}
}

// NewListMetadata builds metadata without items, for commands that emit only
// the stderr hint (see [EmitListPageHint]).
func NewListMetadata(r ListResult, flags *pflag.FlagSet, opt ListOptions) ListMetadata {
	applied, available := listFilters(flags, opt)
	ctx := opt.Context
	if ctx == nil {
		ctx = map[string]any{}
	}
	warnings := slices.Clone(opt.Warnings)
	if warnings == nil {
		warnings = []string{}
	}
	return ListMetadata{
		Truncated: r.truncated,
		Limits:    ListLimits{Requested: copyInt(r.requested), HardCap: copyInt(r.hardcap)},
		Counts:    ListCounts{Returned: r.returned, Total: copyInt(r.total)},
		Filters:   ListFilters{Applied: applied, Available: available},
		Next:      listNext(r, opt),
		Warnings:  warnings,
		Context:   ctx,
	}
}

func listNext(r ListResult, opt ListOptions) *string {
	if !r.truncated {
		return nil
	}
	if opt.Next != nil {
		return opt.Next(r)
	}
	if r.hardcap != nil || r.noNext {
		return nil
	}
	argv := opt.Argv
	if argv == nil {
		argv = os.Args
	}
	if len(argv) == 0 {
		return nil
	}
	var cmd string
	switch {
	case r.total != nil:
		cmd = BuildListLimitCommand(argv, 0)
	case r.returned > 0:
		cmd = BuildListLimitCommand(argv, 2*r.returned)
	default:
		return nil
	}
	return &cmd
}

func listFilters(flags *pflag.FlagSet, opt ListOptions) (map[string]any, []string) {
	applied := map[string]any{}
	available := make([]string, 0, len(opt.FilterFlags))
	for _, name := range opt.FilterFlags {
		var f *pflag.Flag
		if flags != nil {
			f = flags.Lookup(name)
		}
		if f == nil {
			panic(fmt.Sprintf("output: ListOptions.FilterFlags names --%s, which is not a flag of this command", name))
		}
		available = append(available, "--"+name)
		if f.Changed {
			applied["--"+name] = flagValue(flags, f)
		}
	}
	maps.Copy(applied, opt.Applied)
	slices.Sort(available)
	return applied, available
}

// flagValue types a flag's value by its pflag Type() so the JSON reads as the
// user typed it: numbers as numbers, repeated flags as arrays, maps as objects.
func flagValue(flags *pflag.FlagSet, f *pflag.Flag) any {
	s := f.Value.String()
	switch f.Value.Type() {
	case "string":
		return s
	case "bool":
		if b, err := strconv.ParseBool(s); err == nil {
			return b
		}
	case "int", "int8", "int16", "int32", "int64", "count":
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return n
		}
	case "uint", "uint8", "uint16", "uint32", "uint64":
		if n, err := strconv.ParseUint(s, 10, 64); err == nil {
			return n
		}
	case "float32", "float64":
		if n, err := strconv.ParseFloat(s, 64); err == nil {
			return n
		}
	case "duration":
		return s
	case "stringSlice", "stringArray":
		if sv, ok := f.Value.(pflag.SliceValue); ok {
			return append([]string{}, sv.GetSlice()...)
		}
	case "intSlice":
		if v, err := flags.GetIntSlice(f.Name); err == nil {
			return append([]int{}, v...)
		}
	case "stringToString":
		if v, err := flags.GetStringToString(f.Name); err == nil {
			return v
		}
	}
	return s
}

func copyInt(p *int) *int {
	if p == nil {
		return nil
	}
	return new(*p)
}

// limitPtr turns an effective limit into limits.requested: nil when unbounded.
func limitPtr(limit int) *int {
	if limit <= 0 {
		return nil
	}
	return new(limit)
}
