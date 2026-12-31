package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/forgediff"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

func TestDiffCLI(t *testing.T) {
	dir, env := initE2ERepo(t)
	st, err := gitstore.Open(t.Context(), dir, gitstore.OpenOptions{Env: env, ArchiveName: "mirror"})
	if err != nil {
		t.Fatal(err)
	}
	runDiff := func(want int, args ...string) string {
		t.Helper()
		var out, diagnostic bytes.Buffer
		code := run(append([]string{"diff", "--repo-dir", dir, "--ref", st.ArchiveRef()}, args...), &out, &diagnostic)
		if code != want || want != 0 && (out.Len() != 0 || diagnostic.Len() == 0) || want == 0 && diagnostic.Len() != 0 {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out.String(), diagnostic.String())
		}
		return out.String()
	}
	runDiff(1, "--json")
	load := func(name string) *archive.Snapshot {
		t.Helper()
		s, err := archive.LoadFixtureDir(filepath.Join("..", "..", "internal", "archive", "testdata", "v1_"+name))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	publish := func(s *archive.Snapshot) string {
		t.Helper()
		p, err := st.Publish(t.Context(), s, gitstore.PublishOptions{AcknowledgeDisclosure: true})
		if err != nil {
			t.Fatal(err)
		}
		return p.TipOID
	}
	root := publish(load("baseline"))
	var initial diffReport
	if err := json.Unmarshal([]byte(runDiff(0, "--json")), &initial); err != nil || initial.From != nil || initial.To.OID != root || initial.Summary.Added != 2 {
		t.Fatalf("initial: %+v, %v", initial, err)
	}
	s := load("incremental")
	title := "Fix\x1b[2J\nforged\u009b31m\u202e"
	s.PullRequests[0].Title = title
	s.Manifest.Limitations = append(s.Manifest.Limitations, "partial_review_coverage_since_last_full")
	reviews := s.Manifest.Coverage["reviews"]
	zero := 0
	reviews.ParentsScanned = &zero
	reviews.ScannedParentNumbers = nil
	s.Manifest.Coverage["reviews"] = reviews
	tip := publish(s)
	source := captureE2ESourceState(t, dir, env)
	human := runDiff(0)
	for _, want := range []string{"0 added, 1 changed, 0 missing", "PR #42", "title edited", "comments: 1 added", "partial review coverage", "1 unconfirmed"} {
		if !strings.Contains(human, want) {
			t.Fatalf("missing %q in %s", want, human)
		}
	}
	raw := runDiff(0, "--json", "--pr", "42")
	if raw != runDiff(0, root, tip, "--pr=42", "--json") || raw != runDiff(0, "forge-history-mirror^", "forge-history-mirror", "--json", "--pr", "42") {
		t.Fatal("default, OID and named comparisons differ")
	}
	for _, out := range []string{raw, human} {
		if strings.ContainsAny(out, "\x1b\u009b\u202e") || strings.Contains(out, "\nforged") || strings.Contains(out, "Closes #17") || strings.Contains(out, "<script>") {
			t.Fatalf("unsafe output: %q", out)
		}
	}
	var got diffReport
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != 1 || got.Ref != st.ArchiveRef() || got.From.OID != root || got.To.OID != tip || got.To.Coverage["reviews"] != "affected_parents" ||
		got.To.Unconfirmed["issues/17/comments/201.json"] != "absent_in_full_scan" || len(got.Items) != 1 ||
		got.Items[0].Title != title || got.Items[0].Discussion[0].ID != "203" {
		t.Fatal(raw)
	}
	if out := runDiff(0, "--issue", "17", "--json"); !strings.Contains(out, `"items": []`) || strings.Contains(out, `"title":`) {
		t.Fatal(out)
	}
	if out := runDiff(0, root, root); !strings.Contains(out, "No item changes observed.") {
		t.Fatal(out)
	}
	if out := runDiff(0, tip, root); !strings.Contains(out, "comments: 1 missing") {
		t.Fatal(out)
	}
	runDiff(1, "--issue", "42")
	runDiff(1, "--json", "HEAD", tip)
	assertE2ESourceState(t, source, captureE2ESourceState(t, dir, env))
	if oid, ok, err := st.ResolveRefStrict(t.Context(), st.ArchiveRef()); err != nil || !ok || oid != tip {
		t.Fatalf("archive moved: %q %v", oid, err)
	}
	// Packed refs can contain bytes that JSON would silently replace, even
	// on filesystems that forbid those bytes in loose ref names.
	invalidRef := "refs/heads/forge-history-\xff"
	if err := os.WriteFile(filepath.Join(st.CommonDir, "packed-refs"), []byte(tip+" "+invalidRef+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, diag bytes.Buffer
	if code := run([]string{"diff", "--repo-dir", dir, "--ref", invalidRef, "--json"}, &out, &diag); code != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "UTF-8") {
		t.Errorf("lossy ref: exit %d, stdout bytes %d, stderr %q", code, out.Len(), diag.String())
	}

	t.Setenv("GIT_DIR", dir)
	runDiff(1, "--json")
}

func TestDiffUsage(t *testing.T) {
	for _, args := range [][]string{{"--ref="}, {"--issue", "0"}, {"--pr=-1"}, {"--issue", "bad"}, {"--issue", "1", "--pr", "2"}, {"--pr", "1", "--pr", "2"}, {"one"}, {"one", "two", "three"}, {"--unknown"}} {
		var out, diag bytes.Buffer
		if code := run(append([]string{"diff"}, args...), &out, &diag); code != 2 || diag.Len() == 0 || out.Len() != 0 {
			t.Errorf("%v: %d %q %q", args, code, out.String(), diag.String())
		}
	}
	for _, args := range [][]string{{"help", "diff"}, {"diff", "--help"}} {
		var out, diag bytes.Buffer
		if run(args, &out, &diag) != 0 || !strings.Contains(out.String(), "--issue") || !strings.Contains(out.String(), "--ref") || diag.Len() != 0 {
			t.Fatal(out.String(), diag.String())
		}
	}
}

func TestDiffTerminal(t *testing.T) {
	unsafe := "name\x1b]8;;url\a\u009b\u2066"
	item := forgediff.Item{Kind: "issue", Number: 38, State: "open", PreviousState: "closed", Title: unsafe, BodyChanged: true, Change: "changed",
		LabelsAdded: []forgediff.Assignment{{ID: "a", Name: unsafe}}, Milestone: &forgediff.MilestoneChange{After: &forgediff.Assignment{ID: "b", Name: unsafe}},
	}
	report := diffReport{Ref: "refs/heads/forge-history", To: &diffEndpoint{Mode: "full"}, Result: forgediff.Result{Items: []forgediff.Item{item}}}
	var b bytes.Buffer
	if err := printDiff(&b, report); err != nil {
		t.Fatal(err)
	}
	if s := b.String(); strings.ContainsAny(s, "\x1b\a\u009b\u2066") || !strings.Contains(s, "closed -> open") || !strings.Contains(s, "body edited") || !strings.Contains(s, "milestone none ->") {
		t.Fatal(s)
	}
}
