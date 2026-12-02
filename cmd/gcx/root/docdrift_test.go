package root_test

import (
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/spf13/cobra"
)

// Static checks over the documentation tree. They run as ordinary Go tests, so
// they are part of `mise run gate` and the CI Tests job, and they read only
// git-tracked files so a contributor's local scratch files cannot change the
// result. docs/sources/cli-reference.md is generated at release time and is
// excluded everywhere.
//
// Like the skills drift test, none of these checks carries an occurrence-count
// floor: they assert structure (every link resolves, every anchor exists) and
// the negative fixtures at the bottom prove each check can actually fail.

const cliReferencePath = "docs/sources/cli-reference.md"

func docRepoRoot() string { return filepath.Join("..", "..", "..") }

// trackedMarkdown returns the repo-relative paths of every git-tracked
// markdown file except the generated CLI reference.
func trackedMarkdown(t *testing.T) []string {
	t.Helper()

	out, err := exec.CommandContext(t.Context(), "git", "-C", docRepoRoot(), "ls-files", "-z", "--", "*.md").Output() //nolint:gosec // fixed arguments; the root is a constant relative path
	if err != nil {
		t.Fatalf("cannot enumerate tracked markdown with git: %v", err)
	}
	var files []string
	for rel := range strings.SplitSeq(strings.TrimRight(string(out), "\x00"), "\x00") {
		// CLAUDE.md is a symlink to AGENTS.md; scanning both reports every finding twice
		if rel == "" || rel == cliReferencePath || rel == "CLAUDE.md" {
			continue
		}
		// a tracked file deleted in the working tree is a pending removal
		if _, err := os.Stat(filepath.Join(docRepoRoot(), rel)); err != nil {
			continue
		}
		files = append(files, rel)
	}
	return files
}

func isRootMarkdown(rel string) bool { return !strings.Contains(rel, "/") }

// linkScope: root *.md, docs/**/*.md except docs/sources/, .agents/skills/**/*.md.
func inLinkScope(rel string) bool {
	switch {
	case isRootMarkdown(rel):
		return true
	case strings.HasPrefix(rel, "docs/sources/"):
		return false
	default:
		return strings.HasPrefix(rel, "docs/") || strings.HasPrefix(rel, ".agents/skills/")
	}
}

// isReleaseText reports the historical or generated release text, which
// records files and commands from past releases and so cannot be held to
// today's tree.
func isReleaseText(rel string) bool { return rel == "CHANGELOG.md" || rel == ".release-notes.md" }

// inPathScope: root *.md and docs/**/*.md except the RFCs, which describe
// proposals and history by design and legitimately name files that never
// existed or no longer do, and the release text (CHANGELOG.md, .release-notes.md).
func inPathScope(rel string) bool {
	return (isRootMarkdown(rel) || strings.HasPrefix(rel, "docs/")) &&
		!strings.HasPrefix(rel, "docs/rfcs/") && !isReleaseText(rel)
}

// inCommandScope: same files as inPathScope. Release text is excluded there too.
func inCommandScope(rel string) bool {
	return inPathScope(rel)
}

func readTracked(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(docRepoRoot(), rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// Markdown scanning helpers
// ---------------------------------------------------------------------------

// proseLine is a line outside any fenced code block with its 1-based line number.
type proseLine struct {
	n    int
	text string
}

// proseLines returns the lines of content that are outside fenced code blocks;
// fence lines themselves are dropped.
func proseLines(content string) []proseLine {
	var out []proseLine
	var fence string // the opening fence marker, "" when outside a fence
	for i, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		out = append(out, proseLine{i + 1, line})
	}
	return out
}

// codeSpans splits a prose line into its inline code spans and the remainder
// with every span replaced by spaces (so link syntax is not read out of code).
func codeSpans(line string) ([]string, string) {
	var spans []string
	var b strings.Builder
	for i := 0; i < len(line); {
		if line[i] != '`' {
			b.WriteByte(line[i])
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
			b.WriteString(line[open:])
			break
		}
		spans = append(spans, line[i:i+end])
		b.WriteString(strings.Repeat(" ", len(delim)*2+end))
		i += end + len(delim)
	}
	return spans, b.String()
}

var (
	inlineLinkRe = regexp.MustCompile(`\]\(<?([^)\s>]+)>?(?:\s+"[^"]*")?\)`)
	refDefRe     = regexp.MustCompile(`^\s{0,3}\[[^\]]+\]:\s*<?(\S+?)>?\s*$`)
	schemeRe     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	headingRe    = regexp.MustCompile(`^ {0,3}#{1,6}\s+(.*?)(?:\s+#+)?\s*$`)
	customIDRe   = regexp.MustCompile(`\s*\{#([A-Za-z0-9_.:-]+)\}\s*$`)
	htmlAnchorRe = regexp.MustCompile(`<a\s[^>]*(?:id|name)="([^"]+)"`)
	mdLinkTextRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
)

type mdLink struct {
	line   int
	target string
}

// relativeLinks returns the link targets in content that must resolve on disk:
// inline and reference-style links, excluding URLs with a scheme, protocol-
// relative and site-absolute paths, and templated placeholders.
func relativeLinks(content string) []mdLink {
	var links []mdLink
	add := func(n int, target string) {
		switch {
		case target == "",
			schemeRe.MatchString(target),
			strings.HasPrefix(target, "//"),
			strings.HasPrefix(target, "/"),
			strings.ContainsAny(target, "<>{}$"):
			return
		}
		links = append(links, mdLink{n, target})
	}
	for _, pl := range proseLines(content) {
		_, masked := codeSpans(pl.text)
		for _, m := range inlineLinkRe.FindAllStringSubmatch(masked, -1) {
			add(pl.n, m[1])
		}
		if m := refDefRe.FindStringSubmatch(masked); m != nil {
			add(pl.n, m[1])
		}
	}
	return links
}

// splitTarget separates a link target into its file part and fragment, with
// the file part URL-decoded and any query dropped.
func splitTarget(target string) (string, string) {
	file, fragment, _ := strings.Cut(target, "#")
	file, _, _ = strings.Cut(file, "?")
	if dec, err := url.PathUnescape(file); err == nil {
		file = dec
	}
	if dec, err := url.PathUnescape(fragment); err == nil {
		fragment = dec
	}
	return file, fragment
}

// resolveLink returns the repo-relative path a link in file `rel` points at.
func resolveLink(rel, file string) string {
	if file == "" {
		return rel
	}
	return path.Clean(path.Join(path.Dir(rel), file))
}

// headingAnchors returns every anchor a markdown document defines: GitHub-
// slugified headings (duplicates get -1, -2, ...), explicit {#id} suffixes and
// HTML <a id=…>/<a name=…> anchors.
func headingAnchors(content string) map[string]bool {
	anchors := map[string]bool{}
	seen := map[string]int{}
	for _, pl := range proseLines(content) {
		for _, m := range htmlAnchorRe.FindAllStringSubmatch(pl.text, -1) {
			anchors[m[1]] = true
		}
		m := headingRe.FindStringSubmatch(pl.text)
		if m == nil {
			continue
		}
		text := m[1]
		if c := customIDRe.FindStringSubmatch(text); c != nil {
			anchors[c[1]] = true
			text = customIDRe.ReplaceAllString(text, "")
		}
		slug := githubSlug(text)
		if n := seen[slug]; n > 0 {
			anchors[fmt.Sprintf("%s-%d", slug, n)] = true
		} else {
			anchors[slug] = true
		}
		seen[slug]++
	}
	return anchors
}

// githubSlug mirrors GitHub's heading anchors: render links and code to their
// text, lowercase, drop punctuation other than hyphen and underscore, and turn
// spaces into hyphens.
func githubSlug(heading string) string {
	heading = mdLinkTextRe.ReplaceAllString(heading, "$1")
	heading = strings.NewReplacer("`", "", "*", "").Replace(heading)
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(heading)) {
		switch {
		case r == ' ':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Check 1: relative links resolve; no prose RFC numbers
// ---------------------------------------------------------------------------

// proseRFCRe matches gcx RFC numbers written in prose ("RFC 023"). The
// trailing word boundary keeps four-digit IETF RFCs (RFC 3339, RFC 7644, …)
// out. A repo path or link to the RFC file is the durable pointer; a bare
// number goes stale when an RFC is deleted or renumbered.
var proseRFCRe = regexp.MustCompile(`\bRFC \d{3}\b`)

// linkProblems reports relative links in content (the file at repo-relative
// path rel under root) that do not resolve to a file or directory.
func linkProblems(root, rel, content string) []string {
	var problems []string
	for _, l := range relativeLinks(content) {
		file, _ := splitTarget(l.target)
		if file == "" {
			continue // pure #fragment: covered by the anchor check
		}
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(resolveLink(rel, file)))); err != nil {
			problems = append(problems, fmt.Sprintf("%s:%d: broken link %q", rel, l.line, l.target))
		}
	}
	return problems
}

// rfcProseProblems reports prose mentions of gcx RFC numbers outside code fences.
func rfcProseProblems(rel, content string) []string {
	var problems []string
	for _, pl := range proseLines(content) {
		if m := proseRFCRe.FindString(pl.text); m != "" {
			problems = append(problems, fmt.Sprintf("%s:%d: prose %q; link the RFC file instead of citing its number", rel, pl.n, m))
		}
	}
	return problems
}

func TestDocsRelativeLinksResolve(t *testing.T) {
	scanned := 0
	for _, rel := range trackedMarkdown(t) {
		if !inLinkScope(rel) {
			continue
		}
		scanned++
		content := readTracked(t, rel)
		for _, p := range linkProblems(docRepoRoot(), rel, content) {
			t.Error(p)
		}
		for _, p := range rfcProseProblems(rel, content) {
			t.Error(p)
		}
	}
	if scanned == 0 {
		t.Fatal("no markdown files in link scope; the file listing is broken")
	}
}

// ---------------------------------------------------------------------------
// Check 2: #anchors resolve to headings
// ---------------------------------------------------------------------------

// anchorProblems reports links whose #fragment matches no heading in the
// target markdown file. Fragments on non-markdown targets (e.g. #L10 on Go
// files) and on the generated CLI reference are not checked.
func anchorProblems(root, rel, content string) []string {
	var problems []string
	cache := map[string]map[string]bool{}
	for _, l := range relativeLinks(content) {
		file, fragment := splitTarget(l.target)
		if fragment == "" {
			continue
		}
		target := resolveLink(rel, file)
		if path.Ext(target) != ".md" || target == cliReferencePath {
			continue
		}
		anchors, ok := cache[target]
		if !ok {
			b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(target)))
			if err != nil {
				continue // a missing file is the link check's finding
			}
			anchors = headingAnchors(string(b))
			cache[target] = anchors
		}
		if !anchors[strings.ToLower(fragment)] && !anchors[fragment] {
			problems = append(problems, fmt.Sprintf("%s:%d: anchor #%s not found in %s", rel, l.line, fragment, target))
		}
	}
	return problems
}

func TestDocsHeadingAnchorsResolve(t *testing.T) {
	for _, rel := range trackedMarkdown(t) {
		if !inLinkScope(rel) {
			continue
		}
		for _, p := range anchorProblems(docRepoRoot(), rel, readTracked(t, rel)) {
			t.Error(p)
		}
	}
}

// ---------------------------------------------------------------------------
// Check 3: backticked repo paths exist
// ---------------------------------------------------------------------------

var (
	repoPathRootRe = regexp.MustCompile(`^(?:cmd|internal|docs|scripts|\.agents|\.github|claude-plugin)/`)
	goSymbolRe     = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z_][A-Za-z0-9_]*)+$`)
	lineSuffixRe   = regexp.MustCompile(`(?::\d+(?:-\d+)?|#L\d+(?:-L\d+)?)$`)
)

// docPathAllowance is an intentional reference to a path that is not on disk.
type docPathAllowance struct {
	file string // repo-relative markdown file
	path string // the backticked text
}

// docIntentionalPaths lists backticked repo paths that are deliberately not on
// disk. These are permanent allowances scoped to one file, not drift.
func docIntentionalPaths() []docPathAllowance {
	return []docPathAllowance{}
}

// fileExtensions returns the extensions that mark a span as a file, not a Go symbol.
func fileExtensions() []string {
	return []string{".md", ".go", ".yaml", ".yml", ".json", ".sh", ".rego", ".txt", ".toml", ".html", ".js", ".ts", ".sql"}
}

func hasFileExtension(last string) bool {
	return slices.ContainsFunc(fileExtensions(), func(ext string) bool { return strings.HasSuffix(last, ext) })
}

// pathToCheck maps a backticked span to the path to stat, suppressing spans
// that are not literal file references, by class rather than by instance:
//   - templates and globs: <placeholder>, {a,b}, *, ..., NNN, $VAR
//   - Go symbol references such as internal/output.ListMeta, where the part
//     before the first dot in the last segment is an existing directory
//     (never when the last segment ends in a file extension, so a missing
//     docs/design.md is not excused by an existing docs/design/)
//   - file:line and file#Lnn suffixes are stripped before the lookup
//
// It returns the path to stat, or "" when the span is suppressed.
func pathToCheck(root, span string) string {
	if strings.ContainsAny(span, "<>{}*$|(),;") || strings.Contains(span, "...") || strings.Contains(span, "NNN") {
		return ""
	}
	span = lineSuffixRe.ReplaceAllString(span, "")
	span = strings.TrimRight(span, "/.")
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(span))); err == nil {
		return ""
	}
	dir, last := path.Split(span)
	if goSymbolRe.MatchString(last) && !hasFileExtension(last) {
		stem, _, _ := strings.Cut(last, ".")
		pkg := dir + stem
		if st, err := os.Stat(filepath.Join(root, filepath.FromSlash(pkg))); err == nil && st.IsDir() {
			return ""
		}
	}
	return span
}

// backtickPathProblems reports backticked repo-root-relative paths in prose
// that do not exist under root and are not suppressed or allowed. The matched
// allowances are recorded in used so the caller can detect stale entries.
func backtickPathProblems(root, rel, content string, allow []docPathAllowance, used map[docPathAllowance]bool) []string {
	var problems []string
	for _, pl := range proseLines(content) {
		spans, _ := codeSpans(pl.text)
		for _, span := range spans {
			span = strings.TrimSpace(span)
			if !repoPathRootRe.MatchString(span) || strings.ContainsAny(span, " \t") {
				continue
			}
			missing := pathToCheck(root, span)
			if missing == "" {
				continue
			}
			if a := (docPathAllowance{rel, span}); slices.Contains(allow, a) {
				used[a] = true
				continue
			}
			problems = append(problems, fmt.Sprintf("%s:%d: backticked path `%s` does not exist", rel, pl.n, span))
		}
	}
	return problems
}

func TestDocsBacktickedPathsExist(t *testing.T) {
	allow := docIntentionalPaths()
	used := map[docPathAllowance]bool{}
	for _, rel := range trackedMarkdown(t) {
		if !inPathScope(rel) {
			continue
		}
		for _, p := range backtickPathProblems(docRepoRoot(), rel, readTracked(t, rel), allow, used) {
			t.Error(p)
		}
	}
	for _, a := range allow {
		if !used[a] {
			t.Errorf("docIntentionalPaths entry {%s, %s} is stale: the path now exists or is no longer mentioned; remove it", a.file, a.path)
		}
	}
}

// ---------------------------------------------------------------------------
// Check 4: gcx commands and flags in docs match the command tree
// ---------------------------------------------------------------------------

// docIntentionalReferences lists mentions of gcx commands or flags that the
// docs make deliberately although the command tree does not have them: for
// example a removed command named as historical context. These are permanent
// allowances, not drift. contains is matched against the validation message.
func docIntentionalReferences() []driftAllowance {
	return []driftAllowance{
		// error-handling contract table: the invocations are deliberately
		// invalid so the table can show what the CLI does on a bad flag
		{"docs/design/errors.md", "unknown flag --invalid-flag on `gcx`"},
		// cost table abbreviates "any write action" as `gcx irm oncall …`;
		// the ellipsis is prose, not a subcommand
		{"docs/reference/costs.md", "unknown command `gcx irm oncall …`"},
		{"docs/reference/costs.md", "unknown command `gcx irm incidents …`"},
		// `gcx User` is a Grafana role name ("gcx" OAuth app, User role),
		// not an invocation
		{"docs/reference/login.md", "unknown command `gcx User`"},
	}
}

// invocationProblems validates every gcx invocation in content against the
// command tree, skipping those matched by allow. Matched allowances are
// recorded in used.
func invocationProblems(rootCmd *cobra.Command, rel, content string, allow []driftAllowance, used map[driftAllowance]bool) []string {
	var problems []string
	for _, inv := range extractInvocations(content) {
		verr := validateInvocation(rootCmd, inv.args)
		if verr == nil {
			continue
		}
		msg := fmt.Sprintf("`%s`: %v", inv, verr)
		allowed := false
		for _, a := range allow {
			if a.file == rel && strings.Contains(msg, a.contains) {
				used[a] = true
				allowed = true
			}
		}
		if !allowed {
			problems = append(problems, fmt.Sprintf("%s:%d: %s", rel, inv.line, msg))
		}
	}
	return problems
}

func TestDocsGcxInvocationsMatchCommandTree(t *testing.T) {
	rootCmd := buildRootCmd()
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()

	allow := docIntentionalReferences()
	used := map[driftAllowance]bool{}
	total := 0
	for _, rel := range trackedMarkdown(t) {
		if !inCommandScope(rel) {
			continue
		}
		content := readTracked(t, rel)
		total += len(extractInvocations(content))
		for _, p := range invocationProblems(rootCmd, rel, content, allow, used) {
			t.Error(p)
		}
	}
	for _, a := range allow {
		if !used[a] {
			t.Errorf("docIntentionalReferences entry {%s, %s} is stale; remove it", a.file, a.contains)
		}
	}
	if total == 0 {
		t.Fatal("extracted no gcx invocations from the docs; extraction or scoping is broken")
	}
}

// ---------------------------------------------------------------------------
// Check 5: negative fixtures — every check must fail on bad input
// ---------------------------------------------------------------------------

// writeDocFixture materialises files (repo-relative path -> content) under a
// temp root and returns it.
func writeDocFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for _, rel := range slices.Sorted(maps.Keys(files)) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(files[rel]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func requireProblem(t *testing.T, problems []string, want string) {
	t.Helper()
	if len(problems) == 0 {
		t.Fatalf("check passed on bad input; want a problem containing %q", want)
	}
	if !strings.Contains(strings.Join(problems, "\n"), want) {
		t.Fatalf("problems %q do not contain %q", problems, want)
	}
}

func requireClean(t *testing.T, problems []string) {
	t.Helper()
	if len(problems) != 0 {
		t.Fatalf("check failed on good input: %q", problems)
	}
}

func TestDocLinkCheck(t *testing.T) {
	root := writeDocFixture(t, map[string]string{
		"docs/a.md":     "# A\n",
		"docs/dir/x.md": "# X\n",
	})
	t.Run("broken link fails", func(t *testing.T) {
		requireProblem(t, linkProblems(root, "docs/b.md", "See [a](missing.md).\n"), `broken link "missing.md"`)
	})
	t.Run("broken reference-style link fails", func(t *testing.T) {
		requireProblem(t, linkProblems(root, "docs/b.md", "[a]: missing.md\n"), "broken link")
	})
	t.Run("valid links pass", func(t *testing.T) {
		content := "[a](a.md) [d](dir/) [up](../docs/a.md#top) [web](https://example.com/x.md)\n" +
			"`[code](nope.md)` is not a link\n```\n[fenced](nope.md)\n```\n"
		requireClean(t, linkProblems(root, "docs/b.md", content))
	})
}

func TestDocRFCProseCheck(t *testing.T) {
	t.Run("prose RFC number fails", func(t *testing.T) {
		requireProblem(t, rfcProseProblems("docs/b.md", "Decided in RFC 023.\n"), `"RFC 023"`)
	})
	t.Run("IETF RFCs and code fences pass", func(t *testing.T) {
		content := "RFC 1918, RFC 3339 and RFC 7644 are IETF.\n```\nRFC 023\n```\n"
		requireClean(t, rfcProseProblems("docs/b.md", content))
	})
}

func TestDocAnchorCheck(t *testing.T) {
	root := writeDocFixture(t, map[string]string{
		"docs/a.md": "# Title\n\n## Setup `x`\n\n## Dupe\n\n## Dupe\n\n## Custom {#my-id}\n\n```\n# not a heading\n```\n",
	})
	t.Run("broken anchor fails", func(t *testing.T) {
		requireProblem(t, anchorProblems(root, "docs/b.md", "[a](a.md#nope)\n"), "anchor #nope not found in docs/a.md")
	})
	t.Run("broken same-file anchor fails", func(t *testing.T) {
		requireProblem(t, anchorProblems(root, "docs/a.md", "[a](#nope)\n"), "anchor #nope")
	})
	t.Run("heading in code fence is not an anchor", func(t *testing.T) {
		requireProblem(t, anchorProblems(root, "docs/b.md", "[a](a.md#not-a-heading)\n"), "not found")
	})
	t.Run("valid anchors pass", func(t *testing.T) {
		content := "[1](a.md#title) [2](a.md#setup-x) [3](a.md#dupe) [4](a.md#dupe-1) [5](a.md#my-id) [6](a.md#Title) [7](a.md#Setup-x)\n"
		requireClean(t, anchorProblems(root, "docs/b.md", content))
	})
}

func TestGithubSlug(t *testing.T) {
	for in, want := range map[string]string{
		"Rules and code conventions":   "rules-and-code-conventions",
		"Datasource extensions & more": "datasource-extensions--more",
		"`gcx api` [link](x.md)":       "gcx-api-link",
		"Under_score, v1.2":            "under_score-v12",
	} {
		if got := githubSlug(in); got != want {
			t.Errorf("githubSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDocBacktickPathCheck(t *testing.T) {
	root := writeDocFixture(t, map[string]string{
		"internal/output/x.go": "package output\n",
		"docs/a.md":            "# A\n",
		"docs/design/x.md":     "# X\n",
		"cmd/gcx/root/x.go":    "package root\n",
	})
	check := func(content string, allow []docPathAllowance) []string {
		return backtickPathProblems(root, "docs/b.md", content, allow, map[docPathAllowance]bool{})
	}
	t.Run("missing path fails", func(t *testing.T) {
		requireProblem(t, check("See `internal/gone/file.go`.\n", nil), "`internal/gone/file.go` does not exist")
	})
	t.Run("existing, symbol, template and line-suffixed paths pass", func(t *testing.T) {
		content := "`internal/output/x.go` `internal/output.ListMeta` `internal/output/x.go:12` `docs/a.md#L3` " +
			"`internal/<provider>/x.go` `cmd/gcx/{a,b}` `internal/*/x.go` `docs/rfcs/NNN-x.md` `internal/...` `gcx internal/gone`\n"
		requireClean(t, check(content, nil))
	})
	t.Run("missing file named like an existing directory fails", func(t *testing.T) {
		requireProblem(t, check("See `docs/design.md`.\n", nil), "`docs/design.md` does not exist")
		requireProblem(t, check("See `cmd/gcx/root.go`.\n", nil), "`cmd/gcx/root.go` does not exist")
	})
	t.Run("allowance suppresses and is tracked", func(t *testing.T) {
		a := docPathAllowance{"docs/b.md", "internal/gone/file.go"}
		used := map[docPathAllowance]bool{}
		requireClean(t, backtickPathProblems(root, "docs/b.md", "`internal/gone/file.go`\n", []docPathAllowance{a}, used))
		if !used[a] {
			t.Error("allowance use was not recorded")
		}
	})
	t.Run("fenced paths are ignored", func(t *testing.T) {
		requireClean(t, check("```\n`internal/gone/file.go`\n```\n", nil))
	})
}

func TestDocInvocationCheck(t *testing.T) {
	rootCmd := buildRootCmd()
	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()
	check := func(content string, allow []driftAllowance) []string {
		return invocationProblems(rootCmd, "docs/b.md", content, allow, map[driftAllowance]bool{})
	}
	t.Run("unknown command fails", func(t *testing.T) {
		requireProblem(t, check("Run `gcx kg health` first.\n", nil), "unknown command `gcx kg health`")
	})
	t.Run("unknown flag fails", func(t *testing.T) {
		requireProblem(t, check("```bash\ngcx resources pull dashboards --all-versions\n```\n", nil), "unknown flag --all-versions")
	})
	t.Run("valid command and alias pass", func(t *testing.T) {
		requireClean(t, check("`gcx slo definitions list` and `gcx synth checks list`\n", nil))
	})
	t.Run("allowance suppresses", func(t *testing.T) {
		requireClean(t, check("`gcx kg health`\n", []driftAllowance{{"docs/b.md", "unknown command `gcx kg health`"}}))
	})
}

func TestDocScopes(t *testing.T) {
	for _, tt := range []struct {
		rel               string
		link, paths, cmds bool
	}{
		{"README.md", true, true, true},
		{"CHANGELOG.md", true, false, false},
		{".release-notes.md", true, false, false},
		{"docs/design/output.md", true, true, true},
		{"docs/rfcs/001-x.md", true, false, false},
		{"docs/sources/guide.md", false, true, true},
		{".agents/skills/x/SKILL.md", true, false, false},
		{"claude-plugin/README.md", false, false, false},
	} {
		if got := inLinkScope(tt.rel); got != tt.link {
			t.Errorf("inLinkScope(%s) = %v, want %v", tt.rel, got, tt.link)
		}
		if got := inPathScope(tt.rel); got != tt.paths {
			t.Errorf("inPathScope(%s) = %v, want %v", tt.rel, got, tt.paths)
		}
		if got := inCommandScope(tt.rel); got != tt.cmds {
			t.Errorf("inCommandScope(%s) = %v, want %v", tt.rel, got, tt.cmds)
		}
	}
}
