package root_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The options pattern (CONTRIBUTING.md § Rules and code conventions) says a
// command has an `opts` struct, a `setup(flags)` method that binds its flags,
// a `Validate()` method, and a constructor that wires them together.
//
// This ratchet checks the crisp AST-level part of that shape: a leaf command
// constructor must not bind flags inline on the command (cmd.Flags().StringVar,
// cmd.PersistentFlags().Bool, ...); flags are bound by an options-struct method
// (`setup`, `setup*`, `bindFlags`, `BindFlags`). Constructors that bind no flags
// at all are fine: a flagless command needs no empty setup. Validate() is not
// required either.
//
// A "leaf command constructor" is a top-level function or method returning
// *cobra.Command whose body contains a cobra.Command literal with a RunE or Run
// field. Constructors that only delegate to another constructor have no such
// literal and are not judged; neither are group commands without a handler.
//
// Existing offenders are listed in testdata/non_options_pattern_commands.json.
// New commands must follow the pattern; the list only ever shrinks.

const nonOptionsPatternFixture = "testdata/non_options_pattern_commands.json"

// optionsPatternRoots are the repo-relative trees whose command files are scanned.
func optionsPatternRoots() []string {
	return []string{"cmd/gcx", "internal/providers", "internal/datasources", "internal/assistant", "internal/signals"}
}

func TestConsistency_NoNewNonOptionsPatternCommands(t *testing.T) {
	raw, err := os.ReadFile(nonOptionsPatternFixture)
	if err != nil {
		t.Fatalf("reading fixture: %v", err)
	}
	var entries []string
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("parsing fixture: %v", err)
	}
	if !slices.IsSorted(entries) {
		t.Errorf("%s must be sorted", nonOptionsPatternFixture)
	}
	grandfathered := make(map[string]bool, len(entries))
	for _, e := range entries {
		grandfathered[e] = true
	}

	repoRoot := filepath.Join("..", "..", "..")
	judged := map[string]bool{}  // every non-compliant constructor found
	scanned := map[string]bool{} // every leaf constructor found, compliant or not
	for _, tree := range optionsPatternRoots() {
		err := filepath.WalkDir(filepath.Join(repoRoot, tree), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(repoRoot, p)
			rel = filepath.ToSlash(rel)
			file, err := parser.ParseFile(token.NewFileSet(), p, nil, 0)
			if err != nil {
				return err
			}
			for _, c := range leafCommandConstructors(file) {
				scanned[rel+":"+c.name] = true
				if c.inlineFlags {
					judged[rel+":"+c.name] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walking %s: %v", tree, err)
		}
	}
	if len(scanned) == 0 {
		t.Fatal("found no leaf command constructors; the scan or the AST rule is broken")
	}

	var added, stale []string
	for id := range judged {
		if !grandfathered[id] {
			added = append(added, id)
		}
	}
	for _, id := range entries {
		if !judged[id] {
			stale = append(stale, id)
		}
	}
	slices.Sort(added)
	slices.Sort(stale)
	for _, id := range added {
		t.Errorf("%s binds flags inline on the command (cmd.Flags().*/PersistentFlags().*) instead of in an options-struct method: declare an opts type with a setup(flags *pflag.FlagSet) method, bind every flag there, and wire it in the constructor (CONTRIBUTING.md § Rules and code conventions). Do not add it to %s.", id, nonOptionsPatternFixture)
	}
	for _, id := range stale {
		t.Errorf("%s entry %q no longer violates the options pattern (or no longer exists). Remove it from the fixture.", nonOptionsPatternFixture, id)
	}
}

func TestLeafCommandConstructors(t *testing.T) {
	const src = `package x

import (
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type goodOpts struct{ name string }

func (o *goodOpts) setup(f *pflag.FlagSet) { f.StringVar(&o.name, "name", "", "") }

// compliant: wires an options struct.
func newGoodCmd() *cobra.Command {
	opts := &goodOpts{}
	cmd := &cobra.Command{Use: "good", RunE: func(*cobra.Command, []string) error { return nil }}
	opts.setup(cmd.Flags())
	return cmd
}

// non-compliant: binds flags inline with no options struct.
func newBadCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{Use: "bad", RunE: func(*cobra.Command, []string) error { return nil }}
	cmd.Flags().StringVar(&name, "name", "", "")
	return cmd
}

// compliant: bindFlags / BindFlags options methods.
func newBindCmd() *cobra.Command {
	opts := &goodOpts{}
	cmd := &cobra.Command{Use: "bind", RunE: func(*cobra.Command, []string) error { return nil }}
	opts.bindFlags(cmd.Flags())
	return cmd
}

func newBindExportedCmd() *cobra.Command {
	opts := &goodOpts{}
	cmd := &cobra.Command{Use: "bind", RunE: func(*cobra.Command, []string) error { return nil }}
	opts.BindFlags(cmd.Flags())
	return cmd
}

// non-compliant: flags bound through a local holding cmd.Flags().
func newLocalCmd() *cobra.Command {
	var name string
	cmd := &cobra.Command{Use: "local", RunE: func(*cobra.Command, []string) error { return nil }}
	f := cmd.Flags()
	f.StringVar(&name, "name", "", "")
	return cmd
}

// non-compliant: persistent flag set held in a var declaration.
func newLocalVarCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "lv", Run: func(*cobra.Command, []string) {}}
	var pf = cmd.PersistentFlags()
	pf.Bool("x", false, "")
	return cmd
}

// non-compliant: AddFlag / AddFlagSet bind flags too.
func newAddFlagCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "af", Run: func(*cobra.Command, []string) {}}
	cmd.Flags().AddFlag(nil)
	return cmd
}

func newAddFlagSetCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "afs", Run: func(*cobra.Command, []string) {}}
	cmd.Flags().AddFlagSet(nil)
	return cmd
}

// compliant: local flag set passed to an options method only.
func newLocalOKCmd() *cobra.Command {
	opts := &goodOpts{}
	cmd := &cobra.Command{Use: "lok", Run: func(*cobra.Command, []string) {}}
	f := cmd.Flags()
	opts.setup(f)
	return cmd
}

// compliant: flagless leaf command.
func newFlaglessCmd() *cobra.Command {
	return &cobra.Command{Use: "flagless", RunE: func(*cobra.Command, []string) error { return nil }}
}

// non-compliant: an ioOpts.setup helper does not excuse inline flags.
func newMixedCmd() *cobra.Command {
	ioOpts := &goodOpts{}
	var extra string
	cmd := &cobra.Command{Use: "mixed", RunE: func(*cobra.Command, []string) error { return nil }}
	ioOpts.setup(cmd.Flags())
	cmd.Flags().StringVar(&extra, "extra", "", "")
	return cmd
}

// non-compliant: persistent flags bound inline.
func newPersistentCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "p", Run: func(*cobra.Command, []string) {}}
	cmd.PersistentFlags().String("x", "", "")
	return cmd
}

// compliant: Flags() used for lookup only, not binding.
func newLookupCmd() *cobra.Command {
	opts := &goodOpts{}
	cmd := &cobra.Command{Use: "l", Run: func(c *cobra.Command, _ []string) { _ = c.Flags().Changed("x") }}
	opts.setupExtra(cmd.Flags())
	return cmd
}

// flagless method with a Run handler.
func (s *svc) runCmd() *cobra.Command {
	return &cobra.Command{Use: "run", Run: func(*cobra.Command, []string) {}}
}

// not judged: group command without a handler.
func newGroupCmd() *cobra.Command { return &cobra.Command{Use: "group"} }

// not judged: delegates to another constructor.
func newWrapCmd() *cobra.Command { return newBadCmd() }

// not judged: does not return *cobra.Command.
func helper() string { return "" }
`
	file, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range leafCommandConstructors(file) {
		got[c.name] = c.inlineFlags
	}
	want := map[string]bool{
		"newGoodCmd": false, "newBadCmd": true, "newBindCmd": false, "newBindExportedCmd": false,
		"newFlaglessCmd": false, "newMixedCmd": true, "newPersistentCmd": true, "newLookupCmd": false,
		"svc.runCmd": false, "newLocalCmd": true, "newLocalVarCmd": true, "newAddFlagCmd": true,
		"newAddFlagSetCmd": true, "newLocalOKCmd": false,
	}
	if len(got) != len(want) {
		t.Fatalf("got constructors %v, want %v", got, want)
	}
	for name, wantInline := range want {
		if g, ok := got[name]; !ok || g != wantInline {
			t.Errorf("constructor %s: inlineFlags=%v (found=%v), want %v", name, g, ok, wantInline)
		}
	}
}

type leafConstructor struct {
	name        string // funcName or Recv.funcName
	inlineFlags bool   // body binds flags directly on a command's Flags()/PersistentFlags()
}

// flagBindingRe matches pflag.FlagSet methods that define a flag.
var flagBindingRe = regexp.MustCompile(`^(AddFlag|AddFlagSet|Var|VarP|(String|Bool|Int|Int8|Int16|Int32|Int64|Uint|Uint8|Uint16|Uint32|Uint64|Float32|Float64|Duration|Count|IP|IPNet|IPMask|BytesHex|BytesBase64|StringSlice|StringArray|StringToString|StringToInt|StringToInt64|IntSlice|Int32Slice|Int64Slice|UintSlice|Float32Slice|Float64Slice|BoolSlice|DurationSlice|IPSlice)(Var|P|VarP)?)$`)

// isFlagSetCall reports whether expr is a call of Flags() or PersistentFlags().
func isFlagSetCall(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Flags" || sel.Sel.Name == "PersistentFlags")
}

// flagSetLocals returns the names of local variables assigned from Flags() or
// PersistentFlags() in body, so `f := cmd.Flags(); f.StringVar(...)` is judged
// like the inline form.
func flagSetLocals(body *ast.BlockStmt) map[string]bool {
	locals := map[string]bool{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, rhs := range x.Rhs {
					if id, ok := x.Lhs[i].(*ast.Ident); ok && isFlagSetCall(rhs) {
						locals[id.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			if len(x.Names) == len(x.Values) {
				for i, v := range x.Values {
					if isFlagSetCall(v) {
						locals[x.Names[i].Name] = true
					}
				}
			}
		}
		return true
	})
	return locals
}

// isFlagSetExpr reports whether expr is a Flags()/PersistentFlags() call or a
// local variable holding one.
func isFlagSetExpr(expr ast.Expr, locals map[string]bool) bool {
	if id, ok := expr.(*ast.Ident); ok {
		return locals[id.Name]
	}
	return isFlagSetCall(expr)
}

// leafCommandConstructors returns every top-level function or method in file
// that returns *cobra.Command and builds a cobra.Command literal with a RunE
// or Run handler, noting whether it binds flags inline on the command.
// Options-struct methods (setup, setup*, bindFlags, BindFlags) receive the
// FlagSet as an argument, so they never count as inline binding.
func leafCommandConstructors(file *ast.File) []leafConstructor {
	var out []leafConstructor
	for _, decl := range file.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Body == nil || !returnsCobraCommandPtr(fd) {
			continue
		}
		var leaf, inline bool
		flagSets := flagSetLocals(fd.Body)
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				if isCobraCommandType(x.Type) && hasHandlerField(x) {
					leaf = true
				}
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok && isFlagSetExpr(sel.X, flagSets) && flagBindingRe.MatchString(sel.Sel.Name) {
					inline = true
				}
			}
			return true
		})
		if !leaf {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			expr := fd.Recv.List[0].Type
			if star, ok := expr.(*ast.StarExpr); ok {
				expr = star.X
			}
			if id, ok := expr.(*ast.Ident); ok {
				name = id.Name + "." + name
			}
		}
		out = append(out, leafConstructor{name: name, inlineFlags: inline})
	}
	return out
}

func returnsCobraCommandPtr(fd *ast.FuncDecl) bool {
	if fd.Type.Results == nil || len(fd.Type.Results.List) != 1 {
		return false
	}
	star, ok := fd.Type.Results.List[0].Type.(*ast.StarExpr)
	return ok && isCobraCommandType(star.X)
}

func isCobraCommandType(expr ast.Expr) bool {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Command" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == "cobra"
}

func hasHandlerField(lit *ast.CompositeLit) bool {
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && (id.Name == "RunE" || id.Name == "Run") {
			return true
		}
	}
	return false
}
