// Package forgediff compares observations in validated archive snapshots.
package forgediff

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/curedbylethe/hypomnema/internal/archive"
)

type Filter struct {
	Kind   string
	Number int64
}

type Result struct {
	Summary Summary `json:"summary"`
	Items   []Item  `json:"items"`
}

type Summary struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Missing int `json:"missing"`
}

// Item identifies a discussion by kind and native ID. Number, title and state
// describe the second snapshot, or the first for a missing item.
type Item struct {
	Kind           string             `json:"kind"`
	ID             string             `json:"id"`
	Number         int64              `json:"number"`
	Title          string             `json:"title"`
	State          string             `json:"state"`
	Change         string             `json:"change"`
	PreviousNumber int64              `json:"previous_number,omitempty"`
	PreviousState  string             `json:"previous_state,omitempty"`
	TitleChanged   bool               `json:"title_changed,omitempty"`
	BodyChanged    bool               `json:"body_changed,omitempty"`
	LabelsAdded    []Assignment       `json:"labels_added,omitempty"`
	LabelsRemoved  []Assignment       `json:"labels_removed,omitempty"`
	Milestone      *MilestoneChange   `json:"milestone,omitempty"`
	Discussion     []DiscussionChange `json:"discussion,omitempty"`
}

type Assignment struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type MilestoneChange struct {
	Before *Assignment `json:"before"`
	After  *Assignment `json:"after"`
}

type DiscussionChange struct {
	Kind          string `json:"kind"`
	ID            string `json:"id"`
	Change        string `json:"change"`
	State         string `json:"state,omitempty"`
	PreviousState string `json:"previous_state,omitempty"`
	BodyChanged   bool   `json:"body_changed,omitempty"`
	CommitChanged bool   `json:"commit_changed,omitempty"`
	AnchorChanged bool   `json:"anchor_changed,omitempty"`
}

type key struct{ kind, id string }

type record struct {
	number       int64
	title, state string
	body         *string
	labels       []string
	milestone    *string
}

type index struct {
	items              map[key]record
	labels, milestones map[string]string
}

func indexSnapshot(s *archive.Snapshot) index {
	x := index{
		items:      make(map[key]record, len(s.Issues)+len(s.PullRequests)),
		labels:     make(map[string]string, len(s.Labels)),
		milestones: make(map[string]string, len(s.Milestones)),
	}
	for _, i := range s.Issues {
		x.items[key{i.Kind, i.ID}] = record{i.Number, i.Title, i.State, i.Body, i.LabelIDs, i.MilestoneID}
	}
	for _, p := range s.PullRequests {
		state := p.State
		if p.MergedAt != nil {
			state = "merged"
		}
		x.items[key{p.Kind, p.ID}] = record{p.Number, p.Title, state, p.Body, p.LabelIDs, p.MilestoneID}
	}
	for _, l := range s.Labels {
		x.labels[l.ID] = l.Name
	}
	for _, m := range s.Milestones {
		x.milestones[m.ID] = m.Title
	}
	return x
}

// Compare expects strictly validated inputs. A nil before denotes an initial
// capture. A zero Filter selects all items. Neither snapshot is modified.
func Compare(before, after *archive.Snapshot, filter Filter) (Result, error) {
	if filter != (Filter{}) && (filter.Number <= 0 || (filter.Kind != archive.KindIssue && filter.Kind != archive.KindPullRequest)) {
		return Result{}, fmt.Errorf("invalid item filter")
	}
	if after == nil {
		return Result{}, fmt.Errorf("missing target snapshot")
	}
	if before == nil {
		before = &archive.Snapshot{Manifest: archive.Manifest{FormatVersion: archive.FormatVersion, Origin: after.Manifest.Origin}}
	}
	a, b := before.Manifest, after.Manifest
	if a.FormatVersion != archive.FormatVersion || b.FormatVersion != archive.FormatVersion {
		return Result{}, archive.ErrUnsupportedVersion
	}
	if a.Origin.Provider != b.Origin.Provider || a.Origin.Instance != b.Origin.Instance || a.Origin.RepositoryID != b.Origin.RepositoryID {
		return Result{}, fmt.Errorf("archive origin mismatch")
	}
	old, now := indexSnapshot(before), indexSnapshot(after)
	discussion, err := compareDiscussion(before, after)
	if err != nil {
		return Result{}, err
	}

	result := Result{Items: []Item{}}
	found := false
	visit := func(k key, prev, cur record) {
		if filter != (Filter{}) && (filter.Kind != k.kind || (filter.Number != cur.number && filter.Number != prev.number)) {
			return
		}
		found = true
		r := cur
		if cur.number == 0 {
			r = prev
		}
		item := Item{Kind: k.kind, ID: k.id, Number: r.number, Title: r.title, State: r.state, Discussion: discussion[k]}
		switch {
		case prev.number == 0:
			item.Change = "added"
			result.Summary.Added++
		case cur.number == 0:
			item.Change = "missing"
			result.Summary.Missing++
		default:
			if !item.compare(prev, cur, old, now) {
				return
			}
			item.Change = "changed"
			result.Summary.Changed++
		}
		slices.SortFunc(item.Discussion, func(a, b DiscussionChange) int {
			return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.ID, b.ID))
		})
		result.Items = append(result.Items, item)
	}
	for k, cur := range now.items {
		visit(k, old.items[k], cur)
	}
	for k, prev := range old.items {
		if _, ok := now.items[k]; !ok {
			visit(k, prev, record{})
		}
	}
	if filter != (Filter{}) && !found {
		return Result{}, fmt.Errorf("%s #%d absent from both snapshots", filter.Kind, filter.Number)
	}
	slices.SortFunc(result.Items, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Number, b.Number), cmp.Compare(a.ID, b.ID))
	})
	return result, nil
}

func (item *Item) compare(prev, cur record, old, now index) bool {
	if prev.number != cur.number {
		item.PreviousNumber = prev.number
	}
	if prev.state != cur.state {
		item.PreviousState = prev.state
	}
	item.TitleChanged = prev.title != cur.title
	item.BodyChanged = !equal(prev.body, cur.body)
	item.LabelsAdded = difference(cur.labels, prev.labels, now.labels)
	item.LabelsRemoved = difference(prev.labels, cur.labels, old.labels)
	if !equal(prev.milestone, cur.milestone) {
		item.Milestone = &MilestoneChange{assignment(prev.milestone, old.milestones), assignment(cur.milestone, now.milestones)}
	}
	return item.PreviousNumber != 0 || item.PreviousState != "" || item.TitleChanged || item.BodyChanged ||
		len(item.LabelsAdded) > 0 || len(item.LabelsRemoved) > 0 || len(item.Discussion) > 0 || item.Milestone != nil
}

func equal[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func assignment(id *string, names map[string]string) *Assignment {
	if id == nil {
		return nil
	}
	return &Assignment{*id, names[*id]}
}

func difference(ids, other []string, names map[string]string) []Assignment {
	if slices.Equal(ids, other) {
		return nil
	}
	seen := make(map[string]bool, len(other))
	for _, id := range other {
		seen[id] = true
	}
	var out []Assignment
	for _, id := range ids {
		if !seen[id] {
			out = append(out, Assignment{id, names[id]})
			seen[id] = true
		}
	}
	slices.SortFunc(out, func(a, b Assignment) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

type entry struct {
	parent key
	body   *string
	state  string
	commit *string
	inline *archive.ReviewComment
}

func entries(s *archive.Snapshot, yield func(key, entry)) {
	for _, c := range s.IssueComments {
		yield(key{c.Kind, c.ID}, entry{parent: key{c.Parent.Kind, c.Parent.ID}, body: c.Body})
	}
	for _, r := range s.Reviews {
		yield(key{r.Kind, r.ID}, entry{parent: key{r.Parent.Kind, r.Parent.ID}, body: r.Body, state: r.State, commit: r.CommitID})
	}
	for i := range s.ReviewComments {
		c := &s.ReviewComments[i]
		yield(key{c.Kind, c.ID}, entry{parent: key{c.Parent.Kind, c.Parent.ID}, body: c.Body, inline: c})
	}
}

func compareDiscussion(before, after *archive.Snapshot) (map[key][]DiscussionChange, error) {
	old := make(map[key]entry, len(before.IssueComments)+len(before.Reviews)+len(before.ReviewComments))
	entries(before, func(k key, e entry) { old[k] = e })
	changes := make(map[key][]DiscussionChange)
	var err error
	entries(after, func(k key, cur entry) {
		prev, ok := old[k]
		delete(old, k)
		d := DiscussionChange{Kind: k.kind, ID: k.id, State: cur.state, Change: "added"}
		if ok {
			if prev.parent != cur.parent {
				err = fmt.Errorf("%s %s has inconsistent parent identities", k.kind, k.id)
				return
			}
			d.Change = "changed"
			if prev.state != cur.state {
				d.PreviousState = prev.state
			}
			d.BodyChanged = !equal(prev.body, cur.body)
			d.CommitChanged = !equal(prev.commit, cur.commit)
			d.AnchorChanged = cur.inline != nil && !sameAnchor(prev.inline, cur.inline)
			if d.PreviousState == "" && !d.BodyChanged && !d.CommitChanged && !d.AnchorChanged {
				return
			}
		}
		changes[cur.parent] = append(changes[cur.parent], d)
	})
	for k, prev := range old {
		changes[prev.parent] = append(changes[prev.parent], DiscussionChange{Kind: k.kind, ID: k.id, State: prev.state, Change: "missing"})
	}
	return changes, err
}

func sameAnchor(a, b *archive.ReviewComment) bool {
	return a.Path == b.Path && a.DiffHunk == b.DiffHunk && equal(a.ReviewID, b.ReviewID) && equal(a.InReplyToID, b.InReplyToID) &&
		equal(a.CommitID, b.CommitID) && equal(a.OriginalCommitID, b.OriginalCommitID) &&
		equal(a.Line, b.Line) && equal(a.OriginalLine, b.OriginalLine) && equal(a.StartLine, b.StartLine) && equal(a.OriginalStart, b.OriginalStart) &&
		equal(a.Side, b.Side) && equal(a.StartSide, b.StartSide) && equal(a.Position, b.Position) &&
		equal(a.OriginalPosition, b.OriginalPosition) && equal(a.SubjectType, b.SubjectType)
}
