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
