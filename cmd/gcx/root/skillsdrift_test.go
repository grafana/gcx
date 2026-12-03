package root_test

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	claudeplugin "github.com/grafana/gcx/claude-plugin"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type driftAllowance struct {
	file     string
	contains string
}

// intentionalReferences lists mentions of removed gcx commands that skills
// reference deliberately as historical context, plus temporary entries for
// commands that have not landed yet. These are allowances, not drift. The
// file is the repo-relative path reported by the drift test, so an allowance
// is scoped to one skill tree.
func intentionalReferences() []driftAllowance {
	return []driftAllowance{
		// Documents the removed `irm oncall alerts` commands and points
		// readers at `alert-groups list-alerts` instead.
		{"claude-plugin/skills/oncall-triage/SKILL.md", "unknown command `gcx irm oncall alerts`"},
		// The skill describes `gcx alert quality list` before the command
		// lands, so remove this allowance with the command's own change.
		{"claude-plugin/skills/fix-alert-quality/SKILL.md", "unknown command `gcx alert quality`"},
	}
}

// TestSkillsGcxInvocationsMatchCommandTree extracts every gcx invocation from
// fenced code blocks and inline spans in both skill trees and validates the
// command path and flags against the real command tree, so skills fail CI when
// the CLI surface moves out from under them.
//
// Both trees are checked: the embedded portable bundle, and the repo-local
// contributor skills under .agents/skills, which agents load from the checkout.
func TestSkillsGcxInvocationsMatchCommandTree(t *testing.T) {
	rootCmd := buildRootCmd()
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()

	// Guarded without invocation-count floors on purpose. A floor is a
	// snapshot of how much the skills currently happen to say, so it either
	// rots as they are rewritten or blocks legitimate consolidation.
	// Coverage is layered instead: TestSkillDocsFromFS proves the walk reaches
	// nested reference markdown, TestExtractInvocations proves extraction from
	// fences and inline spans, and checkSkillInvocations asserts below that
	// each tree was actually discovered and scanned.
	t.Run("claude-plugin/skills", func(t *testing.T) {
		docs, roots := bundledSkillDocs(t), bundledSkillRoots(t)
		checkSkillInvocations(t, rootCmd, "claude-plugin/skills", docs, roots)
	})
	t.Run(".agents/skills", func(t *testing.T) {
		docs, roots := repoLocalSkillDocs(t)
		checkSkillInvocations(t, rootCmd, ".agents/skills", docs, roots)
	})
}

// The debugger agent delegates to the skill but still contains a few gcx
// invocations for loading it. Keep those commands covered without imposing
// skill-root requirements on the Claude-specific agents directory.
func TestDebuggerAgentGcxInvocationsMatchCommandTree(t *testing.T) {
	const rel = "claude-plugin/agents/grafana-debugger.md"
	content, err := os.ReadFile(filepath.Join("..", "..", "..", rel))
	if err != nil {
		t.Fatal(err)
	}
	checkSkillInvocations(t, buildRootCmd(), "claude-plugin/agents", map[string]string{rel: string(content)}, nil)
}

// bundledSkillDocs returns the markdown of the embedded portable skill bundle,
// keyed by repo-relative path.
func bundledSkillDocs(t *testing.T) map[string]string {
	t.Helper()

	const label = "claude-plugin/skills"
	docs, err := skillDocsFromFS(claudeplugin.SkillsFS(), label)
	if err != nil {
		t.Fatalf("walking %s: %v", label, err)
	}
	return docs
}

// bundledSkillRoots returns the skill directory names in the embedded bundle,
// read from the FS root rather than from the markdown walk under test — so a
// walk that stopped recursing is still caught.
func bundledSkillRoots(t *testing.T) []string {
	t.Helper()

	entries, err := fs.ReadDir(claudeplugin.SkillsFS(), ".")
	if err != nil {
		t.Fatalf("reading bundled skill roots: %v", err)
	}

	var roots []string
	for _, e := range entries {
		if e.IsDir() {
			roots = append(roots, e.Name())
		}
	}
	if len(roots) == 0 {
		t.Fatal("found no skill directories in the embedded bundle")
	}
	return roots
}

// skillDocsFromFS returns every markdown file in fsys, keyed by label-prefixed
// repo-relative path.
//
// A skill is SKILL.md *plus* its references/, and the references are where most
// invocations live, so this has to recurse rather than match SKILL.md at each
// root. TestSkillDocsFromFS pins that.
func skillDocsFromFS(fsys fs.FS, label string) (map[string]string, error) {
	docs := map[string]string{}
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || path.Ext(p) != ".md" {
			return nil
		}
		content, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		docs[label+"/"+p] = string(content)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return docs, nil
}

// repoLocalSkillDocs returns the markdown of the repo-local contributor skills
// keyed by repo-relative path, plus the skill roots that markdown is expected to
// cover.
//
// Only git-tracked files are read, and the roots are derived from the same
// tracked listing. That tree is also where a contributor's own harness installs
// third-party skills — they are not gitignored — and a skill this repo does not
// own must not be able to fail this repo's CI with a defect no committed file
// can fix. Deriving roots from disk instead would reintroduce exactly that.
func repoLocalSkillDocs(t *testing.T) (map[string]string, []string) {
	t.Helper()

	repoRoot := filepath.Join("..", "..", "..")
	out, err := exec.CommandContext(t.Context(), "git", "-C", repoRoot, "ls-files", "-z", "--", ".agents/skills").Output()
	if err != nil {
		t.Fatalf("cannot enumerate tracked .agents/skills files with git: %v", err)
	}

	docs := map[string]string{}
	rootSet := map[string]bool{}
	for rel := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		if rel == "" {
			continue
		}
		// ".agents/skills/<root>/SKILL.md" — a tracked SKILL.md directly under a
		// directory is what makes it a skill this repo owns. Exactly four
		// segments: a deeper SKILL.md is a nested sub-skill, and treating its
		// grandparent as a root would demand a SKILL.md that need not exist.
		if parts := strings.Split(rel, "/"); len(parts) == 4 && parts[3] == "SKILL.md" {
			rootSet[parts[2]] = true
		}
		if path.Ext(rel) != ".md" {
			continue
		}
		content, err := os.ReadFile(filepath.Join(repoRoot, rel))
		if err != nil {
			t.Fatalf("reading %s: %v", rel, err)
		}
		docs[rel] = string(content)
	}
	return docs, slices.Sorted(maps.Keys(rootSet))
}

// checkSkillInvocations validates every gcx invocation in docs (repo-relative
// path -> content) against the command tree, and guards against the whole check
// silently passing because nothing was scanned.
//
// The guards are deliberately count-independent: that every skill root
// contributed its SKILL.md (so no root was skipped), and that the tree produced
// at least one invocation (so extraction did not collapse to nothing). How many
// invocations a skill contains is the skill author's business.
//
// Scope of the root check, stated honestly: it catches a root that produced no
// SKILL.md at all. It does NOT catch a walk that recurses one level and stops,
// because that still yields every root's SKILL.md while missing every
// references/ file — TestSkillDocsFromFS is what covers depth, against a
// synthetic FS. And for the repo-local tree the git listing supplies both roots
// and docs, so there the check is a consistency assertion that stays correct if
// that ever becomes a walk.
func checkSkillInvocations(t *testing.T, rootCmd *cobra.Command, label string, docs map[string]string, roots []string) {
	t.Helper()

	if len(docs) == 0 {
		t.Fatalf("discovered no markdown in %s; the tree moved or stopped being walked", label)
	}

	total := 0
	for _, repoPath := range slices.Sorted(maps.Keys(docs)) {
		for _, inv := range extractInvocations(docs[repoPath]) {
			total++
			verr := validateInvocation(rootCmd, inv.args)
			if verr == nil {
				continue
			}
			msg := fmt.Sprintf("`%s`: %v", inv, verr)
			if allowedDrift(repoPath, msg) {
				continue
			}
			t.Errorf("%s:%d: %s", repoPath, inv.line, msg)
		}
	}

	for _, root := range roots {
		if _, ok := docs[label+"/"+root+"/SKILL.md"]; !ok {
			t.Errorf("%s/%s/SKILL.md was not discovered; that skill is unscanned", label, root)
		}
	}

	if total == 0 {
		t.Fatalf("extracted no gcx invocations from %s; extraction is broken", label)
	}
	t.Logf("validated %d gcx invocations from %d markdown files in %s", total, len(docs), label)
}

// TestValidateInvocation pins the validation behaviour of the skills drift
// check against the real command tree: alias resolution, flags written before
// their subcommand (resolved by cobra's Find, not the token position),
// placeholders in command position, and the exact "unknown command"/"unknown
// flag" message formats that the drift test and its allowances match on.
func TestValidateInvocation(t *testing.T) {
	rootCmd := buildRootCmd()
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()

	tests := []struct {
		name    string
		args    []string
		wantErr string // substring of the error, empty for valid
	}{
		{
			name: "simple valid command",
			args: []string{"slo", "definitions", "list"},
		},
		{
			name: "alias resolves",
			args: []string{"synth", "checks", "list"},
		},
		{
			// flags before the subcommand are parsed by the resolved leaf,
			// mirroring cobra: --config exists on the resources subtree only
			name: "leaf flag written before subcommand",
			args: []string{"--config", "x", "resources", "get", "dashboards"},
		},
		{
			name: "placeholder in command position skipped",
			args: []string{"<provider>", "--help"},
		},
		{
			name:    "unknown command",
			args:    []string{"kg", "health"},
			wantErr: "unknown command `gcx kg health`",
		},
		{
			name:    "unknown flag",
			args:    []string{"resources", "pull", "dashboards", "--all-versions"},
			wantErr: "unknown flag --all-versions on `gcx resources pull`",
		},
		{
			name:    "unknown shorthand",
			args:    []string{"resources", "push", "-f", "x.yaml"},
			wantErr: "unknown flag -f on `gcx resources push`",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateInvocation(rootCmd, tt.args)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("validateInvocation(%v) = %v, want nil", tt.args, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("validateInvocation(%v) = %v, want error containing %q", tt.args, err, tt.wantErr)
			}
		})
	}
}

func allowedDrift(file, msg string) bool {
	for _, k := range intentionalReferences() {
		if k.file == file && strings.Contains(msg, k.contains) {
			return true
		}
	}
	return false
}

type invocation struct {
	line int
	args []string // tokens following "gcx"
}

func (inv invocation) String() string {
	return "gcx " + strings.Join(inv.args, " ")
}

var envAssignRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// isShellKeyword reports leading words stripped so invocations inside loops
// and conditionals (e.g. `do gcx ...`) are still recognised.
func isShellKeyword(tok string) bool {
	switch tok {
	case "do", "then", "else", "time", "exec":
		return true
	}
	return false
}

// extractInvocations returns every gcx invocation found in shell-flavoured
// (bash, sh, shell, or bare) fenced code blocks of a markdown document, plus
// invocations in inline code spans of prose and tables outside fences.
func extractInvocations(content string) []invocation {
	lines := strings.Split(content, "\n")
	var invs []invocation
	inFence, shellFence := false, false
	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				inFence = false
				continue
			}
			inFence = true
			lang := strings.TrimSpace(strings.TrimPrefix(trimmed, "```"))
			shellFence = lang == "" || lang == "bash" || lang == "sh" || lang == "shell"
			continue
		}
		if !inFence {
			for _, cmd := range inlineGcxCommands(lines[i]) {
				if args, ok := gcxArgs(cmd); ok {
					invs = append(invs, invocation{line: i + 1, args: args})
				}
			}
			continue
		}
		if !shellFence {
			continue
		}
		start := i
		logical := lines[i]
		for strings.HasSuffix(strings.TrimRight(logical, " \t"), "\\") &&
			i+1 < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "```") {
			logical = strings.TrimSuffix(strings.TrimRight(logical, " \t"), "\\") + " " + lines[i+1]
			i++
		}
		for _, cmd := range parseCommands(logical) {
			if args, ok := gcxArgs(cmd); ok {
				invs = append(invs, invocation{line: start + 1, args: args})
			}
		}
	}
	return invs
}

// gcxCommandWords lists the ways a skill can spell an invocation of this CLI.
// Contributor-facing skills use the built binary (`bin/gcx …`) because
// exercising a fresh build is the point; end-user skills use the installed
// `gcx`. Both resolve against the same command tree, so both are validated.
func gcxCommandWords() []string {
	return []string{"gcx", "bin/gcx", "./bin/gcx"}
}

// isGcxCommandWord reports whether tok is one of the accepted spellings of the
// gcx binary in command position.
func isGcxCommandWord(tok string) bool {
	return slices.Contains(gcxCommandWords(), tok)
}

// inlineGcxCommands returns the simple commands found in backtick code spans
// of a prose or table line. A span opens and closes with equal-length backtick
// runs, so double-backtick spans quoting text with backticks are matched too.
// Only spans starting with a gcx command word (see gcxCommandWords) are treated
// as invocations; anything else (fragments like `--force` or
// `resources delete`) is a mention, not a runnable command.
func inlineGcxCommands(line string) [][]string {
	var cmds [][]string
	for i := 0; i < len(line); {
		if line[i] != '`' {
			i++
			continue
		}
		open := i
		for i < len(line) && line[i] == '`' {
			i++
		}
		delim := line[open:i]
		end := strings.Index(line[i:], delim)
		if end < 0 {
			break
		}
		content := strings.TrimSpace(line[i : i+end])
		i += end + len(delim)
		for _, w := range gcxCommandWords() {
			if strings.HasPrefix(content, w+" ") {
				cmds = append(cmds, parseCommands(content)...)
				break
			}
		}
	}
	return cmds
}

// gcxArgs strips env-var assignment prefixes and shell keywords and reports
// whether the remaining simple command is a gcx invocation.
func gcxArgs(tokens []string) ([]string, bool) {
	for len(tokens) > 0 && (envAssignRe.MatchString(tokens[0]) || isShellKeyword(tokens[0])) {
		tokens = tokens[1:]
	}
	if len(tokens) == 0 || !isGcxCommandWord(tokens[0]) {
		return nil, false
	}
	return tokens[1:], true
}

// placeholderStartRe matches doc placeholders like <uid> or <name|uuid> so
// they are kept as argument tokens instead of being read as redirects.
var placeholderStartRe = regexp.MustCompile(`^<[^<>\s]+>`)

// parseCommands splits a logical shell line into simple commands, splitting on
// pipes, &&, ||, ;, and subshell parens. It recurses into $(...) and backtick
// substitutions so nested gcx calls are extracted too, keeps quoted strings as
// single tokens, and stops collecting arguments at redirects.
func parseCommands(line string) [][]string {
	var (
		cmds   [][]string
		cur    []string
		word   strings.Builder
		inWord bool
	)
	flushWord := func() {
		if inWord {
			cur = append(cur, word.String())
			word.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if len(cur) > 0 {
			cmds = append(cmds, cur)
			cur = nil
		}
	}
	i := 0
	for i < len(line) {
		c := line[i]
		switch {
		case c == '\'':
			i = scanSingleQuoted(line, i+1, &word)
			inWord = true
		case c == '"':
			var nested [][]string
			nested, i = scanDoubleQuoted(line, i+1, &word)
			cmds = append(cmds, nested...)
			inWord = true
		case c == '$' && i+1 < len(line) && line[i+1] == '(':
			inner, next := captureParen(line, i+2)
			cmds = append(cmds, parseCommands(inner)...)
			word.WriteString("$(...)")
			inWord = true
			i = next
		case c == '`':
			end := strings.IndexByte(line[i+1:], '`')
			if end < 0 {
				i = len(line)
				break
			}
			cmds = append(cmds, parseCommands(line[i+1:i+1+end])...)
			word.WriteString("$(...)")
			inWord = true
			i += end + 2
		case c == ' ' || c == '\t':
			flushWord()
			i++
		case c == '|' || c == ';' || c == '&' || c == '(' || c == ')':
			flushCmd()
			i++
		case c == '<':
			if m := placeholderStartRe.FindString(line[i:]); m != "" {
				word.WriteString(m)
				inWord = true
				i += len(m)
				break
			}
			flushCmd()
			i++
		case c == '>':
			// drop a bare fd-number word so 2>/dev/null leaves no stray arg
			if inWord && isDigits(word.String()) {
				word.Reset()
				inWord = false
			}
			flushCmd()
			i++
		case c == '#' && !inWord:
			flushCmd()
			return cmds
		case c == '\\' && i+1 < len(line):
			word.WriteByte(line[i+1])
			inWord = true
			i += 2
		default:
			word.WriteByte(c)
			inWord = true
			i++
		}
	}
	flushCmd()
	return cmds
}

// scanSingleQuoted consumes a single-quoted section starting just after the
// opening quote, appending its content to word; it returns the index just
// past the closing quote.
func scanSingleQuoted(line string, i int, word *strings.Builder) int {
	end := strings.IndexByte(line[i:], '\'')
	if end < 0 {
		word.WriteString(line[i:])
		return len(line)
	}
	word.WriteString(line[i : i+end])
	return i + end + 1
}

// scanDoubleQuoted consumes a double-quoted section starting just after the
// opening quote, appending its content to word, honouring backslash escapes
// and recursing into $(...) substitutions. It returns commands found in the
// substitutions and the index just past the closing quote.
func scanDoubleQuoted(line string, i int, word *strings.Builder) ([][]string, int) {
	var cmds [][]string
	for i < len(line) && line[i] != '"' {
		if line[i] == '\\' && i+1 < len(line) {
			word.WriteByte(line[i+1])
			i += 2
			continue
		}
		if line[i] == '$' && i+1 < len(line) && line[i+1] == '(' {
			inner, next := captureParen(line, i+2)
			cmds = append(cmds, parseCommands(inner)...)
			word.WriteString("$(...)")
			i = next
			continue
		}
		word.WriteByte(line[i])
		i++
	}
	return cmds, i + 1
}

// captureParen returns the content up to the parenthesis matching an already
// consumed "$(" plus the index just past the closing paren, skipping over
// quoted sections.
func captureParen(line string, start int) (string, int) {
	depth := 1
	i := start
	for i < len(line) {
		switch line[i] {
		case '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return line[start:], len(line)
			}
			i += end + 2
			continue
		case '"':
			j := i + 1
			for j < len(line) && line[j] != '"' {
				if line[j] == '\\' {
					j++
				}
				j++
			}
			i = j + 1
			continue
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return line[start:i], i + 1
			}
		}
		i++
	}
	return line[start:], len(line)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isPlaceholder(tok string) bool {
	return strings.ContainsAny(tok, "<>{}[]") || strings.HasPrefix(tok, "$")
}

func isFlagToken(tok string) bool {
	if len(tok) < 2 || tok[0] != '-' {
		return false
	}
	// negative numbers and placeholder-ish tokens are not flags
	return !isDigits(strings.TrimLeft(tok, "-")) && !isPlaceholder(tok)
}

// validateInvocation resolves the subcommand path of a single gcx invocation
// against the real command tree and checks that every flag used exists on the
// resolved command (including persistent flags inherited from parents).
//
// Resolution is cobra's own Find, which skips flag tokens the way execution
// would - so a flag may legally appear before the subcommand it belongs to
// (e.g. `gcx --config x resources get`, where --config lives on the resources
// subtree).
func validateInvocation(rootCmd *cobra.Command, args []string) error {
	// Find's own error only covers root-level unknowns (legacyArgs); the
	// post-check below reports those and deeper ones uniformly.
	cmd, remaining, _ := rootCmd.Find(args)

	// Find stops descending at the first token that is not a subcommand;
	// that token is the first positional of the remaining args.
	if tok := firstPositional(cmd, remaining); tok != "" {
		if isPlaceholder(tok) {
			// placeholder in command position: the rest cannot be resolved
			return nil
		}
		if !cmd.Runnable() && cmd.HasSubCommands() {
			return fmt.Errorf("unknown command `gcx %s`", strings.Join(append(pathOf(cmd), tok), " "))
		}
	}
	cmdPath := "gcx"
	if p := pathOf(cmd); len(p) > 0 {
		cmdPath += " " + strings.Join(p, " ")
	}

	// pass 2: validate every flag against the resolved leaf
	for i := 0; i < len(args); i++ {
		tok := args[i]
		if tok == "--" {
			break
		}
		if !isFlagToken(tok) {
			continue
		}
		name, _, hasValue := strings.Cut(tok, "=")
		if long, isLong := strings.CutPrefix(name, "--"); isLong {
			if long == "help" || long == "version" {
				continue
			}
			f := cmd.Flag(long)
			if f == nil {
				return fmt.Errorf("unknown flag %s on `%s`", name, cmdPath)
			}
			if !hasValue && f.NoOptDefVal == "" {
				i++ // the next token is this flag's value
			}
			continue
		}
		shorts := name[1:]
		for k := range len(shorts) {
			s := string(shorts[k])
			// the help flag is registered lazily by cobra at execute time
			if s == "h" {
				continue
			}
			f := shorthand(cmd, s)
			if f == nil {
				return fmt.Errorf("unknown flag -%s on `%s`", s, cmdPath)
			}
			if f.NoOptDefVal != "" {
				continue // bool-like: further letters may be more shorthands
			}
			// non-bool: the rest of the token, an =value, or the next token is its value
			if k == len(shorts)-1 && !hasValue {
				i++
			}
			break
		}
	}
	return nil
}

// firstPositional returns the first non-flag token in remaining, skipping
// flag values: a known bool-like flag consumes nothing, while known value
// flags and unknown space-separated flags consume the next token, mirroring
// the stripFlags heuristic cobra's Find used to produce remaining.
func firstPositional(cmd *cobra.Command, remaining []string) string {
	for i := 0; i < len(remaining); i++ {
		tok := remaining[i]
		if tok == "--" {
			return ""
		}
		if !isFlagToken(tok) {
			return tok
		}
		name, _, hasValue := strings.Cut(tok, "=")
		if hasValue {
			continue
		}
		if long, isLong := strings.CutPrefix(name, "--"); isLong {
			if f := cmd.Flag(long); f != nil && f.NoOptDefVal != "" {
				continue
			}
			i++
			continue
		}
		// cobra only consumes a value for single-letter shorthands
		if short := name[1:]; len(short) == 1 {
			if f := shorthand(cmd, short); f != nil && f.NoOptDefVal != "" {
				continue
			}
			i++
		}
	}
	return ""
}

// pathOf returns the command path below the root.
func pathOf(cmd *cobra.Command) []string {
	var names []string
	for c := cmd; c.HasParent(); c = c.Parent() {
		names = append([]string{c.Name()}, names...)
	}
	return names
}

func shorthand(cmd *cobra.Command, s string) *pflag.Flag {
	if f := cmd.Flags().ShorthandLookup(s); f != nil {
		return f
	}
	return cmd.InheritedFlags().ShorthandLookup(s)
}
