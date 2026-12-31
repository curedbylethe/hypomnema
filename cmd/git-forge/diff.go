package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/curedbylethe/hypomnema/internal/archive"
	"github.com/curedbylethe/hypomnema/internal/forgediff"
	"github.com/curedbylethe/hypomnema/internal/gitstore"
)

type diffReport struct {
	Version      int           `json:"version"`
	Ref          string        `json:"ref"`
	Provider     string        `json:"provider"`
	Instance     string        `json:"instance"`
	RepositoryID string        `json:"repository_id"`
	From         *diffEndpoint `json:"from"`
	To           *diffEndpoint `json:"to"`
	forgediff.Result
}

type diffEndpoint struct {
	OID         string            `json:"oid"`
	Mode        string            `json:"mode"`
	Coverage    map[string]string `json:"coverage"`
	Unconfirmed map[string]string `json:"unconfirmed"`
	Limitations []string          `json:"limitations"`
}

func endpoint(oid string, s *archive.Snapshot) *diffEndpoint {
	if s == nil {
		return nil
	}
	m := s.Manifest
	e := &diffEndpoint{OID: oid, Mode: m.Run.Mode, Coverage: map[string]string{}, Unconfirmed: map[string]string{}, Limitations: m.Limitations}
	for fam, c := range m.Coverage {
		e.Coverage[fam] = c.Mode
	}
	for _, u := range m.Unconfirmed {
		e.Unconfirmed[u.Path] = u.Reason
	}
	return e
}

func cmdDiff(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repoDir := fs.String("repo-dir", ".", "Source Git repository directory")
	var ref string
	fs.Func("ref", "Explicit archive ref", func(value string) error {
		if value == "" || ref != "" {
			return fmt.Errorf("provide one full archive ref")
		}
		ref = value
		return nil
	})
	asJSON := fs.Bool("json", false, "Emit JSON")
	var filter forgediff.Filter
	selectItem := func(kind string) func(string) error {
		return func(value string) error {
			if filter.Kind != "" {
				return fmt.Errorf("specify only one of --issue or --pr")
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 {
				return fmt.Errorf("expected a positive item number")
			}
			filter = forgediff.Filter{Kind: kind, Number: n}
			return nil
		}
	}
	fs.Func("issue", "Issue number", selectItem(archive.KindIssue))
	fs.Func("pr", "Pull request number", selectItem(archive.KindPullRequest))
	if done, code := parseCommandFlags(fs, reorderReadArgs(args, "issue", "pr"), "diff", stdout, stderr); done {
		return code
	}
	if fs.NArg() != 0 && fs.NArg() != 2 {
		fmt.Fprintln(stderr, "usage: git forge diff [flags] [<commit> <commit>]")
		return 2
	}

	ctx, stop := signalContext()
	defer stop()
	st, err := gitstore.Open(ctx, *repoDir, gitstore.OpenOptions{})
	if err != nil {
		return emitCLIError(stderr, "diff", diffError{err}, "", "")
	}
	pair, err := st.LoadSnapshotPair(ctx, ref, fs.Args())
	if err != nil {
		return emitCLIError(stderr, "diff", diffError{err}, "", "")
	}
	result, err := forgediff.Compare(pair.Before, pair.After, filter)
	if err != nil {
		return emitCLIError(stderr, "diff", diffError{err}, "", "")
	}
	origin := pair.After.Manifest.Origin
	report := diffReport{
		Version: 1, Ref: pair.Ref, Provider: origin.Provider, Instance: origin.Instance, RepositoryID: origin.RepositoryID,
		From: endpoint(pair.BeforeOID, pair.Before), To: endpoint(pair.AfterOID, pair.After), Result: result,
	}
	if *asJSON {
		err = writeDiffJSON(stdout, report)
	} else {
		err = printDiff(stdout, report)
	}
	if err != nil {
		return emitCLIError(stderr, "diff", diffError{err}, "", "")
	}
	return 0
}

// Validation and Git diagnostics can contain untrusted archive text.
type diffError struct{ error }

func (e diffError) Unwrap() error { return e.error }
func (e diffError) Error() string { return strconv.Quote(e.error.Error()) }

// encoding/json already escapes C0 controls. Escape the remaining terminal
// controls and bidi directives without altering the decoded strings.
func writeDiffJSON(out io.Writer, r diffReport) error {
	var b strings.Builder
	if err := writeJSON(&b, r); err != nil {
		return err
	}
	w := bufio.NewWriter(out)
	s := b.String()
	start := 0
	for i, c := range s {
		if c >= 0x7f && (unicode.IsControl(c) || unicode.Is(unicode.Bidi_Control, c)) {
			w.WriteString(s[start:i])
			fmt.Fprintf(w, "\\u%04x", c)
			start = i + len(string(c))
		}
	}
	w.WriteString(s[start:])
	return w.Flush()
}

func printDiff(out io.Writer, r diffReport) error {
	w := bufio.NewWriter(out)
	from := "empty (initial capture)"
	if r.From != nil {
		from = shortOID(r.From.OID)
	}
	fmt.Fprintf(w, "%q  %s -> %s\n", r.Ref, from, shortOID(r.To.OID))
	if len(r.Items) == 0 {
		fmt.Fprintln(w, "No item changes observed.")
	} else {
		fmt.Fprintf(w, "Items: %d added, %d changed, %d missing\n", r.Summary.Added, r.Summary.Changed, r.Summary.Missing)
	}
	for _, item := range r.Items {
		name := "issue"
		if item.Kind == archive.KindPullRequest {
			name = "PR"
		}
		state := item.State
		if item.PreviousState != "" {
			state = item.PreviousState + " -> " + state
		}
		fmt.Fprintf(w, "%s #%d  %s (%s)  %q\n", name, item.Number, item.Change, state, item.Title)
		var details []string
		if item.PreviousNumber != 0 {
			details = append(details, fmt.Sprintf("was #%d", item.PreviousNumber))
		}
		if item.TitleChanged {
			details = append(details, "title edited")
		}
		if item.BodyChanged {
			details = append(details, "body edited")
		}
		for _, l := range item.LabelsAdded {
			details = append(details, fmt.Sprintf("label +%q", l.Name))
		}
		for _, l := range item.LabelsRemoved {
			details = append(details, fmt.Sprintf("label -%q", l.Name))
		}
		if m := item.Milestone; m != nil {
			details = append(details, "milestone "+milestoneName(m.Before)+" -> "+milestoneName(m.After))
		}
		if len(details) > 0 {
			fmt.Fprintln(w, "  "+strings.Join(details, ", "))
		}
		printDiscussion(w, item.Discussion)
	}
	for _, e := range []*diffEndpoint{r.From, r.To} {
		if e == nil {
			continue
		}
		notes := []string{e.Mode}
		if mode := e.Coverage["reviews"]; mode != "full" {
			notes = append(notes, "reviews="+mode)
		}
		for _, fam := range archive.RequiredCoverageFamilies {
			if fam != "patches" && fam != "reviews" && e.Coverage[fam] == "excluded" {
				notes = append(notes, fam+" excluded")
			}
		}
		if len(e.Unconfirmed) > 0 {
			notes = append(notes, fmt.Sprintf("%d unconfirmed", len(e.Unconfirmed)))
		}
		if slices.Contains(e.Limitations, "partial_review_coverage_since_last_full") {
			notes = append(notes, "partial review coverage")
		}
		if slices.Contains(e.Limitations, "provider_comment_count_discrepancy") {
			notes = append(notes, "comment count discrepancy")
		}
		fmt.Fprintf(w, "  %s  %s\n", shortOID(e.OID), strings.Join(notes, ", "))
	}
	fmt.Fprintln(w, "Snapshots can miss events. Missing records do not establish deletion.")
	return w.Flush()
}

func milestoneName(m *forgediff.Assignment) string {
	if m == nil {
		return "none"
	}
	return strconv.Quote(m.Name)
}

// Group ordinary and inline comments to keep busy discussions compact.
func printDiscussion(w io.Writer, changes []forgediff.DiscussionChange) {
	for _, kind := range []string{archive.KindIssueComment, archive.KindReview, archive.KindReviewComment} {
		counts := map[string]int{}
		for _, d := range changes {
			if d.Kind != kind {
				continue
			}
			if kind == archive.KindReview {
				state := d.State
				if d.PreviousState != "" {
					state = d.PreviousState + " -> " + state
				}
				if d.BodyChanged {
					state += ", body edited"
				}
				if d.CommitChanged {
					state += ", commit changed"
				}
				fmt.Fprintf(w, "  review %s %s (%s)\n", d.ID, d.Change, state)
			} else if d.Change == "changed" {
				if d.BodyChanged {
					counts["edited"]++
				}
				if d.AnchorChanged {
					counts["anchors changed"]++
				}
			} else {
				counts[d.Change]++
			}
		}
		if len(counts) > 0 {
			name := "comments"
			if kind == archive.KindReviewComment {
				name = "inline comments"
			}
			var parts []string
			for _, status := range []string{"added", "edited", "anchors changed", "missing"} {
				if n := counts[status]; n > 0 {
					parts = append(parts, fmt.Sprintf("%d %s", n, status))
				}
			}
			fmt.Fprintf(w, "  %s: %s\n", name, strings.Join(parts, ", "))
		}
	}
}
