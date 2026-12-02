package main

import (
	"os"
	"slices"
	"strings"
	"testing"
)

const testTemplate = `### What

<!-- What does this PR do? -->

### Why

<!-- Why? -->

### PR checklist

<!-- Please complete -->

- [ ] reviewed
`

const validBody = `### What

Adds a thing.

### Why

Because #123.

### PR checklist

- [x] reviewed
`

func TestRequiredHeadings(t *testing.T) {
	got := requiredHeadings(testTemplate)
	want := []string{"What", "Why", "PR checklist"}
	if !slices.Equal(got, want) {
		t.Fatalf("requiredHeadings = %v, want %v", got, want)
	}
}

// The real template must keep yielding sections, so the workflow can never
// pass vacuously after a template rewrite.
func TestRealTemplateParses(t *testing.T) {
	raw, err := os.ReadFile("../../.github/pull_request_template.md")
	if err != nil {
		t.Fatal(err)
	}
	got := requiredHeadings(string(raw))
	for _, h := range []string{"What", "Why", "How it was tested", "PR checklist"} {
		if !slices.Contains(got, h) {
			t.Errorf("template headings %v lack %q", got, h)
		}
	}
	// the untouched template has checklist items but empty What/Why/How sections
	if p := check(string(raw), string(raw)); len(p) != 3 {
		t.Errorf("the unfilled template should fail on its three empty sections, got %q", p)
	}
}

func TestCheck(t *testing.T) {
	tests := []struct {
		name string
		body string
		want []string // substrings of the expected problems, in order; nil = conforming
	}{
		{name: "valid body", body: validBody},
		{name: "valid with CRLF", body: strings.ReplaceAll(validBody, "\n", "\r\n")},
		{name: "extra sections and reordering allowed", body: "### Why\n\nx\n\n### Notes\n\nn\n\n### What\n\ny\n\n### PR checklist\n\n- [ ] a\n"},
		{name: "heading case ignored", body: strings.ReplaceAll(validBody, "### What", "### what")},
		{name: "empty body", body: "", want: []string{`missing section "What"`, `missing section "Why"`, `missing section "PR checklist"`}},
		{name: "missing heading", body: "### What\n\nx\n\n### PR checklist\n\n- [ ] a\n", want: []string{`missing section "Why"`}},
		{name: "only the template comment", body: "### What\n\n<!-- What does this PR do? -->\n\n### Why\n\nbecause\n\n### PR checklist\n\n- [ ] a\n", want: []string{`section "What" is empty`}},
		{name: "only whitespace", body: "### What\n\n   \n\t\n### Why\n\nx\n\n### PR checklist\n\n- [ ] a\n", want: []string{`section "What" is empty`}},
		{name: "multi-line comment is stripped", body: "### What\n\n<!--\nmany\nlines\n-->\n\n### Why\n\nx\n\n### PR checklist\n\n- [ ] a\n", want: []string{`section "What" is empty`}},
		{name: "heading hidden inside a comment does not count", body: "### What\n\nx\n\n<!--\n### Why\n\nhidden\n-->\n\n### PR checklist\n\n- [ ] a\n", want: []string{`missing section "Why"`}},
		{name: "heading inside a code fence does not count", body: "### What\n\nx\n\n```\n### Why\n\nfake\n```\n\n### PR checklist\n\n- [ ] a\n", want: []string{`missing section "Why"`}},
		{name: "hash line in a fence does not end the section", body: "### What\n\n```sh\n# comment\n```\n\n### Why\n\nx\n\n### PR checklist\n\n- [ ] a\n"},
		{name: "unclosed comment is stripped to the end", body: "### What\n\nx\n\n### Why\n\n<!-- forgot to close\nreal-looking text\n\n### PR checklist\n\n- [ ] a\n", want: []string{`section "Why" is empty`, `missing section "PR checklist"`}},
		{name: "comment opener in inline code is not a comment", body: "### What\n\nstrips HTML comments (including unclosed `<!--`)\n\n### Why\n\ny\n\n### How it was tested\n\nz\n\n### PR checklist\n\n- [ ] a\n"},
		{name: "comment opener in a code fence is not a comment", body: "### What\n\n```html\n<!-- example\n```\n\n### Why\n\ny\n\n### PR checklist\n\n- [ ] a\n"},
		{name: "real comment after inline code is still stripped", body: "### What\n\n`x` <!-- gone\n\n### Why\n\ny\n\n### PR checklist\n\n- [ ] a\n", want: []string{`missing section "Why"`, `missing section "PR checklist"`}},
		{name: "emptied checklist", body: "### What\n\nx\n\n### Why\n\ny\n\n### PR checklist\n\n<!-- Please complete -->\n", want: []string{`section "PR checklist" is empty`}},
		{name: "unrelated body", body: "Fixes the bug.", want: []string{`missing section "What"`, `missing section "Why"`, `missing section "PR checklist"`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := check(testTemplate, tt.body)
			if len(got) != len(tt.want) {
				t.Fatalf("check = %q, want %d problems matching %q", got, len(tt.want), tt.want)
			}
			for i, w := range tt.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("problem %d = %q, want it to contain %q", i, got[i], w)
				}
			}
		})
	}
}

func TestCheckRefusesTemplateWithoutSections(t *testing.T) {
	if got := check("no headings here", validBody); len(got) != 1 || !strings.Contains(got[0], "no \"### \" sections") {
		t.Fatalf("check = %q, want the vacuous-template refusal", got)
	}
}
