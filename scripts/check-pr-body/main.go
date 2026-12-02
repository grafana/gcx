// Command check-pr-body verifies that a pull request body follows
// .github/pull_request_template.md.
//
// The required sections are read from the template itself, so the template is
// the only place that defines them: every "### <Heading>" line in the template
// is a required section. A body conforms when each of those headings is present
// and its section has content once HTML comments (the template's placeholder
// instructions) and whitespace are removed. That also covers "### PR checklist":
// the checklist items are the section's content, so deleting the section or
// emptying it fails the check, while ticking or leaving boxes unticked is a
// reviewer's judgement and not checked here.
//
// Section order is not enforced and extra sections are allowed.
//
// Usage: PR_BODY=... check-pr-body [-template .github/pull_request_template.md]
//
// The body is read from the PR_BODY environment variable, never from argv or a
// shell-interpolated expression, so untrusted PR text cannot inject commands.
package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
)

const sectionPrefix = "### "

// htmlCommentRe matches a closed comment, or an unclosed one through the end of
// the input, so a forgotten "-->" cannot turn placeholder text into content.
var htmlCommentRe = regexp.MustCompile(`(?s)<!--(?:.*?-->|.*$)`)

// section is a "### Heading" and the text under it, up to the next heading.
type section struct {
	heading string
	content string
}

// parseSections splits markdown into its level-3 sections after removing HTML
// comments. Lines inside fenced code blocks are section content: a "### Why"
// or "# comment" inside a fence is neither a heading nor a section end. Text before the first "### " line is dropped. A heading of any
// other level ends the current section.
func parseSections(markdown string) []section {
	markdown = htmlCommentRe.ReplaceAllString(markdown, "")
	var sections []section
	var cur *section
	var body []string
	flush := func() {
		if cur != nil {
			cur.content = strings.TrimSpace(strings.Join(body, "\n"))
			sections = append(sections, *cur)
		}
		cur, body = nil, nil
	}
	var fence string // the opening fence marker, "" outside a fence
	for line := range strings.SplitSeq(strings.ReplaceAll(markdown, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			body = append(body, line)
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			body = append(body, line)
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, sectionPrefix):
			flush()
			cur = &section{heading: strings.TrimSpace(strings.TrimPrefix(trimmed, sectionPrefix))}
		case strings.HasPrefix(trimmed, "# "), strings.HasPrefix(trimmed, "## "):
			flush()
		default:
			body = append(body, line)
		}
	}
	flush()
	return sections
}

// requiredHeadings returns the headings of the template's "### " sections.
func requiredHeadings(template string) []string {
	sections := parseSections(template)
	headings := make([]string, 0, len(sections))
	for _, s := range sections {
		headings = append(headings, s.heading)
	}
	return headings
}

// check returns one problem per required heading that is missing from body or
// has no content. It returns nothing when body conforms.
func check(template, body string) []string {
	required := requiredHeadings(template)
	if len(required) == 0 {
		return []string{"the template defines no \"### \" sections; refusing to pass vacuously"}
	}
	have := map[string]string{}
	for _, s := range parseSections(body) {
		key := strings.ToLower(s.heading)
		if _, dup := have[key]; !dup || s.content != "" {
			have[key] = s.content
		}
	}
	var problems []string
	for _, h := range required {
		content, ok := have[strings.ToLower(h)]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("missing section %q%s", h, " (add a \""+sectionPrefix+h+"\" heading)"))
		case content == "":
			problems = append(problems, fmt.Sprintf("section %q is empty: replace the template's comment with your answer", h))
		}
	}
	return problems
}

func main() {
	templatePath := flag.String("template", ".github/pull_request_template.md", "PR template to read the required sections from")
	flag.Parse()

	template, err := os.ReadFile(*templatePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	problems := check(string(template), os.Getenv("PR_BODY"))
	if len(problems) == 0 {
		fmt.Fprintln(os.Stdout, "PR body follows the template.")
		return
	}
	fmt.Fprintf(os.Stderr, "PR body does not follow %s:\n", *templatePath)
	for _, p := range problems {
		fmt.Fprintf(os.Stderr, "  - %s\n", p)
	}
	os.Exit(1)
}
