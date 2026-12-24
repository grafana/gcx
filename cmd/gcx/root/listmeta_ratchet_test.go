package root_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// list_meta is deprecated in favor of the gcx.list envelope
// (docs/design/output.md § Disclose bounded lists with list_meta). This
// ratchet freezes how many references to the list_meta API each non-test file
// holds, so the API can only shrink until the migration deletes it.
//
//   - A file that is not in the map, or whose count rose, fails: use the
//     gcx.list helpers (output.NewListPage, output.EncodeList).
//   - A file whose count fell fails too: lower its entry (or delete it at zero)
//     so the gain stays locked in.
//
// A list_meta PR that lands before the migration must raise the map in its own
// diff, which makes the exception visible in review.
//
// The count is per file and covers references through the internal/output
// import: the functions TruncateCompleteList, TruncatePagedList,
// PagedListMeta, AttachListMeta and EmitListTruncationHint, the ListMeta type
// and the ListMetaKey constant. BindListLimit survives the migration and is
// not counted. internal/output itself is excluded.

var listMetaSymbols = map[string]bool{ //nolint:gochecknoglobals // Read-only symbol set for the ratchet.
	"TruncateCompleteList":   true,
	"TruncatePagedList":      true,
	"PagedListMeta":          true,
	"AttachListMeta":         true,
	"EmitListTruncationHint": true,
	"ListMeta":               true,
	"ListMetaKey":            true,
}

// ratchetAdvice ends the failure message for a new file or a raised count.
const ratchetAdvice = "list_meta is deprecated (docs/design/output.md#disclose-bounded-lists-with-list_meta). Use the gcx.list helpers. If this PR must still add list_meta (a PR already in flight), raise the count in this map in the same diff so reviewers see it."

const outputPkgPath = "github.com/grafana/gcx/internal/output"

// frozenListMetaRefs is generated from the tree: run
// GCX_PRINT_LISTMETA_RATCHET=1 go test ./cmd/gcx/root -run TestListMetaRatchet -v
// to print the current counts.
var frozenListMetaRefs = map[string]int{ //nolint:gochecknoglobals // Frozen ratchet baseline.
	"cmd/gcx/datasources/list.go":                                4,
	"cmd/gcx/docs/search.go":                                     4,
	"internal/datasources/athena/metadata.go":                    5,
	"internal/datasources/prometheus/search.go":                  6,
	"internal/datasources/tempo/baseline.go":                     3,
	"internal/providers/accesspolicies/common.go":                3,
	"internal/providers/accesspolicies/policies.go":              3,
	"internal/providers/agento11y/eval/reviewqueues/commands.go": 6,
	"internal/providers/agento11y/scores/commands.go":            5,
	"internal/providers/alert/quality_commands.go":               3,
	"internal/providers/alert/quality_types.go":                  1,
	"internal/providers/assistant/changereview/commands.go":      2,
	"internal/providers/errortracking/client.go":                 6,
	"internal/providers/errortracking/errors.go":                 1,
	"internal/providers/errortracking/errors_collab.go":          1,
	"internal/providers/errortracking/events_cmd.go":             1,
	"internal/providers/errortracking/facets.go":                 1,
	"internal/providers/errortracking/heatmaps.go":               2,
	"internal/providers/errortracking/raw_events.go":             1,
	"internal/providers/errortracking/releases.go":               2,
	"internal/providers/errortracking/sourcemaps.go":             1,
	"internal/providers/faro/commands.go":                        3,
	"internal/providers/fleet/provider.go":                       3,
	"internal/providers/irm/oncall_commands.go":                  3,
	"internal/providers/irm/oncall_commands_extra.go":            7,
	"internal/providers/k6/commands.go":                          3,
	"internal/providers/k6/v6_commands.go":                       2,
	"internal/providers/metrics/adaptive/commands.go":            3,
	"internal/providers/metrics/adaptive/metrics_commands.go":    4,
	"internal/providers/metrics/list.go":                         4,
	"internal/providers/ml/commands.go":                          3,
	"internal/providers/org/commands.go":                         4,
	"internal/providers/org/service_accounts_codecs.go":          2,
	"internal/providers/org/service_accounts_commands.go":        6,
	"internal/providers/pages/commands.go":                       8,
	"internal/query/athena/types.go":                             1,
	"internal/query/tempo/exceptions.go":                         3,
	"internal/query/tempo/types.go":                              1,
}

func TestListMetaRatchet(t *testing.T) {
	got := listMetaReferenceCounts(t)
	if len(got) == 0 {
		t.Fatal("found no list_meta references; the scan or the AST rule is broken")
	}

	if os.Getenv("GCX_PRINT_LISTMETA_RATCHET") != "" {
		files := make([]string, 0, len(got))
		for f := range got {
			files = append(files, f)
		}
		sort.Strings(files)
		var b strings.Builder
		for _, f := range files {
			fmt.Fprintf(&b, "\t%q: %d,\n", f, got[f])
		}
		t.Logf("current counts:\n%s", b.String())
	}

	var problems []string
	for file, n := range got {
		want, ok := frozenListMetaRefs[file]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s references the deprecated list_meta API %d time(s) but is not in the ratchet map. %s", file, n, ratchetAdvice))
		case n > want:
			problems = append(problems, fmt.Sprintf("%s references the deprecated list_meta API %d time(s), up from %d. %s", file, n, want, ratchetAdvice))
		case n < want:
			problems = append(problems, fmt.Sprintf("%s now has %d list_meta reference(s), down from %d: lower the map entry in listmeta_ratchet_test.go to %d (delete it at zero).", file, n, want, n))
		}
	}
	for file, want := range frozenListMetaRefs {
		if _, ok := got[file]; !ok {
			problems = append(problems, fmt.Sprintf("%s no longer references the list_meta API (map says %d): lower the map by deleting its entry in listmeta_ratchet_test.go.", file, want))
		}
	}
	slices.Sort(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

func TestListMetaReferenceCounting(t *testing.T) {
	const src = `package x

import (
	cmdio "github.com/grafana/gcx/internal/output"
)

type T struct {
	ListMeta *cmdio.ListMeta
}

func f(t T, argv []string) {
	_ = t.ListMeta                         // field access: not counted
	m := cmdio.AttachListMeta(nil, argv)   // counted
	cmdio.EmitListTruncationHint(nil, m)   // counted
	_ = cmdio.ListMetaKey                  // counted
	var l cmdio.BindListLimitLike          // other symbol: not counted
	other.AttachListMeta()                 // different package: not counted
	_ = l
}
`
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	// ListMeta in the struct field type, AttachListMeta, EmitListTruncationHint, ListMetaKey.
	if got := countListMetaRefs(file); got != 4 {
		t.Errorf("countListMetaRefs = %d, want 4", got)
	}
}

func listMetaReferenceCounts(t *testing.T) map[string]int {
	t.Helper()
	repoRoot := filepath.Join("..", "..", "..")
	counts := map[string]int{}
	for _, tree := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, tree), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(repoRoot, p)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				if rel == "internal/output" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			if n := countListMetaRefs(file); n > 0 {
				counts[rel] = n
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", tree, err)
		}
	}
	return counts
}

// countListMetaRefs counts selector references (pkg.Symbol) to the list_meta
// API through the file's import of internal/output, under whatever name the
// file gives it.
func countListMetaRefs(file *ast.File) int {
	names := map[string]bool{}
	for _, imp := range file.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil || p != outputPkgPath {
			continue
		}
		if imp.Name != nil {
			names[imp.Name.Name] = true
		} else {
			names[path.Base(p)] = true
		}
	}
	if len(names) == 0 {
		return 0
	}
	n := 0
	ast.Inspect(file, func(node ast.Node) bool {
		sel, ok := node.(*ast.SelectorExpr)
		if !ok || !listMetaSymbols[sel.Sel.Name] {
			return true
		}
		if x, ok := sel.X.(*ast.Ident); ok && names[x.Name] {
			n++
		}
		return true
	})
	return n
}
