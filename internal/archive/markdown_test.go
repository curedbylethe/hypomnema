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

func TestFormatCodeSpanAndRenderedMetadata(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"plain", "`plain`"},
		{"a`b", "``a`b``"},
		{"a``b```c", "````a``b```c````"},
		{"`lead", "`` `lead ``"},
		{"trail`", "`` trail` ``"},
		{"``", "``` `` ```"},
		{"   ", "`     `"},
		{"a\u202eb\x00`c", "``ab`c``"},
	} {
		if got := formatCodeSpan(tc.in); got != tc.want {
			t.Errorf("formatCodeSpan(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	snap, err := LoadFixtureDir("testdata/v1_baseline")
	if err != nil {
		t.Fatalf("LoadFixtureDir: %v", err)
	}
	alias := "old`alias"
	slug := "acme`widget"
	snap.Manifest.Origin.Slug = slug
	snap.Manifest.Origin.Aliases = []string{alias}
	snap.Manifest.Unconfirmed = []UnconfirmedRecord{{
		Path: "issues/17/record`x.json", Since: "2026-12-18T00:00:00Z", LastSeen: "2026-12-18T00:00:00Z", Reason: "absent`now", Evidence: "checked",
	}}
	snap.Issues[0].Author = &Actor{ID: "id`1", Login: "`issue`", Type: "User"}
	snap.PullRequests[0].Author = &Actor{ID: "id`2", Login: "bob`evil", Type: "User"}
	snap.PullRequests[0].Base.Label = "`base`"
	snap.PullRequests[0].Base.SHA = "bb`bb"
	snap.PullRequests[0].Head.Label = "head``label"
	snap.PullRequests[0].Head.SHA = "cc``cc"
	snap.ReviewComments[0].Path = "pkg/`evil`.go"

	root := string(RenderRootREADME(snap))
	for _, want := range []string{
		formatCodeSpan(slug),
		formatCodeSpan(alias),
		formatCodeSpan(snap.Manifest.Unconfirmed[0].Path),
		formatCodeSpan(snap.Manifest.Unconfirmed[0].Reason),
	} {
		if !strings.Contains(root, want) {
			t.Errorf("root README missing rendered code span %q\n--- got ---\n%s", want, root)
		}
	}
	issue := string(RenderIssueREADME(snap, &snap.Issues[0]))
	if want := formatCodeSpan("`issue`"); !strings.Contains(issue, want) {
		t.Errorf("issue README missing rendered login %q\n--- got ---\n%s", want, issue)
	}
	pull := string(RenderPullREADME(snap, &snap.PullRequests[0]))
	for _, want := range []string{
		formatCodeSpan(snap.PullRequests[0].Author.Login),
		formatCodeSpan(snap.PullRequests[0].Base.Label),
		formatCodeSpan(snap.PullRequests[0].Base.SHA),
		formatCodeSpan(snap.PullRequests[0].Head.Label),
		formatCodeSpan(snap.PullRequests[0].Head.SHA),
		formatCodeSpan(snap.ReviewComments[0].Path),
	} {
		if !strings.Contains(pull, want) {
			t.Errorf("pull README missing rendered code span %q\n--- got ---\n%s", want, pull)
		}
	}
	for _, doc := range []string{root, issue, pull} {
		if strings.ContainsRune(doc, '\u202e') {
			t.Errorf("rendered Markdown still contains bidi override:\n%s", doc)
		}
	}
}
