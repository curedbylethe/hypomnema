package archive

import (
	"strings"
	"testing"
)

func TestSanitizeMarkdownBodyTabIndentedContainers(t *testing.T) {
	input := strings.Join([]string{
		">  \t# Evil Heading",
		">  \t[evil]: javascript:alert(1)",
		">  \t[click][evil]",
		"> Some text",
		">  \t---",
		"> >  \t# Nested Heading",
		"- >  \t# List Heading",
	}, "\n")
	got := SanitizeMarkdownBody(input)
	for _, forbid := range []string{
		">  \t# Evil Heading",
		">  \t[evil]: javascript:alert(1)",
		">  \t[click][evil]",
		"\n>  \t---",
		"> >  \t# Nested Heading",
		"- >  \t# List Heading",
	} {
		if strings.Contains(got, forbid) {
			t.Errorf("sanitized output contains forbidden token %q\n--- got ---\n%s", forbid, got)
		}
	}
	for _, want := range []string{
		"#### Evil Heading",
		"\\[evil\\]:",
		"\\---",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("sanitized output missing %q\n--- got ---\n%s", want, got)
		}
	}
	if strings.Contains(got, "\t") {
		t.Errorf("sanitized output retains leading tab indentation\n--- got ---\n%s", got)
	}
}

func TestSanitizeMarkdownBodyMultilineNestedParenDestinations(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		bad  string
	}{
		{"dangerous link nested parens", "[x](javascript:alert(1)\n)", "javascript:"},
		{"image nested parens", "![tracker](https://evil.example/pixel(1).png\n)", "![tracker]"},
		{"dangerous link nested parens extra line", "[x](javascript:alert(1)\nmore)", "javascript:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeMarkdownBody(tc.in)
			if strings.Contains(got, tc.bad) {
				t.Errorf("sanitized output contains %q\n--- got ---\n%s", tc.bad, got)
			}
		})
	}

	safe := SanitizeMarkdownBody("[ok](https://example.com/a(b))\nnext line")
	if !strings.Contains(safe, "[ok](https://example.com/a(b))\nnext line") {
		t.Errorf("complete balanced destination was altered or folded:\n%s", safe)
	}
}
