package forgediff

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

func fixture(t testing.TB, name string) *archive.Snapshot {
	t.Helper()
	s, err := archive.LoadFixtureDir(filepath.Join("..", "archive", "testdata", "v1_"+name))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func compare(t *testing.T, before, after *archive.Snapshot, f Filter) Result {
	t.Helper()
	got, err := Compare(before, after, f)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestFixtureDelta(t *testing.T) {
	a, b := fixture(t, "baseline"), fixture(t, "incremental")
	got := compare(t, a, b, Filter{})
	// A renamed label, retained unconfirmed comment and updated coverage
	// are not assignment changes or edits.
	want := []DiscussionChange{{Kind: archive.KindIssueComment, ID: "203", Change: "added"}}
	if got.Summary != (Summary{Changed: 1}) || len(got.Items) != 1 || got.Items[0].Number != 42 ||
		!reflect.DeepEqual(got.Items[0].Discussion, want) || len(got.Items[0].LabelsAdded)+len(got.Items[0].LabelsRemoved) != 0 {
		t.Fatalf("unexpected changes: %+v", got)
	}
	if reverse := compare(t, b, a, Filter{}); reverse.Items[0].Discussion[0].Change != "missing" {
		t.Fatal(reverse)
	}
	if unchanged := compare(t, a, b, Filter{archive.KindIssue, 17}); unchanged.Items == nil || len(unchanged.Items) != 0 {
		t.Fatal(unchanged)
	}
	if _, err := Compare(a, b, Filter{archive.KindIssue, 42}); err == nil {
		t.Fatal("matched PR as issue")
	}
}

func TestCompareMeaningfulFields(t *testing.T) {
	a, b := fixture(t, "baseline"), fixture(t, "baseline")
	a.Issues[0].State = "closed"
	a.Issues[0].Body = nil
	empty := ""
	b.Issues[0].Body = &empty
	b.Issues[0].Title = "Edited"
	b.Issues[0].MilestoneID = nil
	b.Labels = append(b.Labels, archive.Label{ID: "10", Name: "regression"})
	b.Issues[0].LabelIDs = []string{"10"}
	a.PullRequests[0].MergedAt = nil // state remains closed on both sides
	b.IssueComments[0].Body = nil
	b.Reviews[1].State = "DISMISSED"
	b.Reviews[1].Body = nil
	b.Reviews[1].CommitID = nil
	b.ReviewComments[0].Body = nil
	b.ReviewComments[1].OriginalLine = nil
	got := compare(t, a, b, Filter{})
	if got.Summary != (Summary{Changed: 2}) || len(got.Items) != 2 {
		t.Fatal(got)
	}
	i, p := got.Items[0], got.Items[1]
	if i.PreviousState != "closed" || i.State != "open" || !i.BodyChanged || !i.TitleChanged ||
		!reflect.DeepEqual(i.LabelsAdded, []Assignment{{"10", "regression"}}) || i.LabelsRemoved[0].ID != "311" ||
		i.Milestone.Before.ID != "51" || i.Milestone.After != nil || !i.Discussion[0].BodyChanged {
		t.Fatalf("issue %+v", i)
	}
	want := []DiscussionChange{
		{Kind: "review", ID: "304", Change: "changed", State: "DISMISSED", PreviousState: "CHANGES_REQUESTED", BodyChanged: true, CommitChanged: true},
		{Kind: "review_comment", ID: "404", Change: "changed", BodyChanged: true},
		{Kind: "review_comment", ID: "405", Change: "changed", AnchorChanged: true},
	}
	if p.PreviousState != "closed" || p.State != "merged" || !reflect.DeepEqual(p.Discussion, want) {
		t.Fatalf("PR %+v", p)
	}
	if rev := compare(t, b, a, Filter{archive.KindIssue, 17}); rev.Items[0].Milestone.After.ID != "51" || rev.Items[0].State != "closed" {
		t.Fatal(rev)
	}
}

func TestStableIDsAndOrder(t *testing.T) {
	a, b := fixture(t, "baseline"), fixture(t, "baseline")
	b.Manifest.Producer.Version = "later"
	b.Manifest.Origin.Slug = "different/slug"
	b.Manifest.Run.End = "2026-12-30T12:00:00Z"
	b.Issues[0].UpdatedAt = b.Manifest.Run.End
	b.Issues[0].Extra = map[string]json.RawMessage{"future": json.RawMessage("true")}
	b.IssueComments[0].UpdatedAt = b.Manifest.Run.End
	a.Issues[0].LabelIDs = []string{"a", "b"}
	b.Issues[0].LabelIDs = []string{"b", "a"}
	slices.Reverse(b.Reviews)
	if got := compare(t, a, b, Filter{}); len(got.Items) != 0 {
		t.Fatal(got)
	}
	initial := compare(t, nil, b, Filter{})
	if initial.Summary != (Summary{Added: 2}) || len(initial.Items[1].Discussion) != 5 || initial.Items[1].Discussion[1].ID != "303" {
		t.Fatal(initial)
	}
	b.Issues[0].Number = 3
	b.IssueComments[0].Parent.Number = 3
	if got := compare(t, a, b, Filter{archive.KindIssue, 17}); got.Items[0].PreviousNumber != 17 || got.Items[0].Number != 3 {
		t.Fatal(got)
	}
	b.Issues[0].Number = 17
	b.Issues[0].ID = "new-id"
	b.IssueComments = b.IssueComments[1:]
	got := compare(t, a, b, Filter{})
	if got.Summary != (Summary{Missing: 1, Added: 1}) || got.Items[0].Change != "missing" || got.Items[1].Change != "added" {
		t.Fatal(got)
	}
}

func TestIncompatibleInputs(t *testing.T) {
	a := fixture(t, "baseline")
	for _, mutate := range []func(*archive.Snapshot){
		func(b *archive.Snapshot) { b.Manifest.Origin.Instance = "other.example" },
		func(b *archive.Snapshot) { b.Manifest.Origin.Provider = "other" },
		func(b *archive.Snapshot) { b.Manifest.Origin.RepositoryID = "other" },
		func(b *archive.Snapshot) { b.IssueComments[0].Parent = b.IssueComments[1].Parent },
	} {
		b := fixture(t, "baseline")
		mutate(b)
		if _, err := Compare(a, b, Filter{}); err == nil {
			t.Fatal("accepted inconsistent identities")
		}
	}
	a.Manifest.FormatVersion++
	if _, err := Compare(nil, a, Filter{}); !errors.Is(err, archive.ErrUnsupportedVersion) {
		t.Fatal(err)
	}
}

func BenchmarkCompare(b *testing.B) {
	a := fixture(b, "baseline")
	for n := 1; n <= 10000; n++ {
		id := strconv.Itoa(n + 1000)
		i := archive.Issue{Kind: archive.KindIssue, ID: id, Number: int64(n + 1000), Title: fmt.Sprintf("Issue %d", n), State: "open"}
		a.Issues = append(a.Issues, i)
		a.IssueComments = append(a.IssueComments, archive.IssueComment{Kind: archive.KindIssueComment, ID: id, Parent: archive.ParentRef{Kind: i.Kind, ID: id, Number: i.Number}})
	}
	after := *a
	after.IssueComments = slices.Clone(a.IssueComments)
	edit := "edited"
	after.IssueComments[len(after.IssueComments)-1].Body = &edit
	b.ReportAllocs()
	for b.Loop() {
		got, err := Compare(a, &after, Filter{})
		if err != nil || got.Summary != (Summary{Changed: 1}) {
			b.Fatal(got.Summary, err)
		}
	}
}
